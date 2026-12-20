package laporan

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // driver database/sql "pgx"

	"app/migrasi"
)

// siapkanDB menerapkan migrasi/0001 ke schema sementara di database TEST_DATABASE_URL (dilewati bila
// kosong, seperti migrasi_test.go) dan menghapus schema itu setelah test.
func siapkanDB(t *testing.T) *sql.DB {
	t.Helper()
	raw := os.Getenv("TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("TEST_DATABASE_URL tidak diisi")
	}
	admin, err := sql.Open("pgx", raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	schema := fmt.Sprintf("t269_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec("DROP SCHEMA " + schema + " CASCADE") })

	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	q.Set("default_query_exec_mode", "simple_protocol") // berkas migrasi berisi banyak pernyataan
	u.RawQuery = q.Encode()
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ddl, err := migrasi.FS.ReadFile("0001_skema_multi_cabang.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(ddl)); err != nil {
		t.Fatalf("migrasi: %v", err)
	}
	return db
}

func ambilAngka(t *testing.T, db *sql.DB, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestStoreSQLRingkas(t *testing.T) {
	db := siapkanDB(t)
	ctx := context.Background()
	s := StoreSQL{DB: db}

	tu := ambilAngka(t, db, `INSERT INTO cabang (kode, nama) VALUES ('TU', 'Toko Utama') RETURNING id`)
	tb := ambilAngka(t, db, `INSERT INTO cabang (kode, nama) VALUES ('TB', 'Toko Baru') RETURNING id`)
	kasir := ambilAngka(t, db,
		`INSERT INTO pengguna (nama_pengguna, nama_lengkap, kata_sandi_hash, peran, cabang_id) VALUES ('rina.kasir', 'Rina', 'x', 'kasir', $1) RETURNING id`, tu)
	terminal := ambilAngka(t, db, `INSERT INTO terminal_kasir (cabang_id, nama) VALUES ($1, 'Kasir 1') RETURNING id`, tu)
	shift := ambilAngka(t, db, `INSERT INTO shift (cabang_id, terminal_id, kasir_id) VALUES ($1, $2, $3) RETURNING id`, tu, terminal, kasir)
	p1 := ambilAngka(t, db, `INSERT INTO produk (barcode, nama, harga_beli, harga_jual) VALUES ('111', 'Indomie', 9999, 3500) RETURNING id`)
	p2 := ambilAngka(t, db, `INSERT INTO produk (barcode, nama, harga_beli, harga_jual) VALUES ('222', 'Teh Botol', 9999, 5000) RETURNING id`)
	for _, c := range []int64{tu, tb} {
		for _, p := range []int64{p1, p2} {
			if _, err := db.Exec(`INSERT INTO produk_cabang (cabang_id, produk_id, stok) VALUES ($1, $2, 100)`, c, p); err != nil {
				t.Fatal(err)
			}
		}
	}

	wib := ZonaLaporan
	n := 0
	// trx membuat transaksi dengan item (produk, qty, harga jual, harga beli snapshot).
	type item struct {
		produk     int64
		qty        int
		jual, beli int64
	}
	trx := func(cabang int64, status string, waktu time.Time, items ...item) {
		t.Helper()
		n++
		var total int64
		for _, it := range items {
			total += int64(it.qty) * it.jual
		}
		var nomor, dibayar any
		if status != "ditahan" {
			nomor, dibayar = fmt.Sprintf("TRX-%d", n), waktu
		}
		id := ambilAngka(t, db,
			`INSERT INTO transaksi (cabang_id, nomor, shift_id, kasir_id, status, subtotal, diskon, total, dibuat_pada, dibayar_pada)
			 VALUES ($1, $2, $3, $4, $5, $6, 0, $6, $7, $8) RETURNING id`, cabang, nomor, shift, kasir, status, total, waktu, dibayar)
		for _, it := range items {
			if _, err := db.Exec(
				`INSERT INTO transaksi_item (cabang_id, transaksi_id, produk_id, qty, harga_jual, harga_beli, diskon) VALUES ($1, $2, $3, $4, $5, $6, 0)`,
				cabang, id, it.produk, it.qty, it.jual, it.beli); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Dalam Mei 2025: dua transaksi selesai dengan dua item (menjaga agar join item tidak melipatgandakan omzet).
	trx(tu, "selesai", time.Date(2025, 5, 10, 10, 0, 0, 0, wib), item{p1, 2, 3500, 2800}, item{p2, 1, 5000, 3900})
	trx(tu, "selesai", time.Date(2025, 5, 31, 23, 30, 0, 0, wib), item{p1, 1, 3500, 2900}) // batas akhir (16:30 UTC)
	trx(tu, "selesai", time.Date(2025, 5, 1, 0, 0, 0, 0, wib), item{p2, 3, 5000, 4000})    // batas awal (30 Apr 17:00 UTC)
	// Di luar periode atau tidak dihitung.
	trx(tu, "selesai", time.Date(2025, 6, 1, 0, 30, 0, 0, wib), item{p1, 5, 3500, 2800}) // 1 Juni WIB (31 Mei 17:30 UTC)
	trx(tu, "selesai", time.Date(2025, 4, 30, 23, 59, 0, 0, wib), item{p1, 5, 3500, 2800})
	trx(tu, "void", time.Date(2025, 5, 12, 9, 0, 0, 0, wib), item{p1, 7, 3500, 2800})
	trx(tu, "refund", time.Date(2025, 5, 13, 9, 0, 0, 0, wib), item{p1, 7, 3500, 2800})
	trx(tu, "ditahan", time.Date(2025, 5, 14, 9, 0, 0, 0, wib), item{p1, 7, 3500, 2800})
	// Cabang lain: satu transaksi merugi.
	trx(tb, "selesai", time.Date(2025, 5, 20, 12, 0, 0, 0, wib), item{p1, 1, 1000, 1500})

	k := Kueri{Mulai: time.Date(2025, 5, 1, 0, 0, 0, 0, wib).UTC(), Akhir: time.Date(2025, 6, 1, 0, 0, 0, 0, wib).UTC()}
	baris, err := s.Ringkas(ctx, k)
	if err != nil {
		t.Fatal(err)
	}
	if len(baris) != 2 || baris[0].CabangID != tu || baris[1].CabangID != tb {
		t.Fatalf("baris: %+v", baris)
	}
	// Omzet TU = 12000 + 3500 + 15000; HPP = (2*2800+3900) + 2900 + 3*4000.
	want := Angka{JumlahTransaksi: 3, Omzet: 30_500, HPP: 9_500 + 2_900 + 12_000}
	if got := baris[0].Angka; got != want {
		t.Errorf("TU = %+v, want %+v", got, want)
	}
	if got, want := baris[1].Angka, (Angka{JumlahTransaksi: 1, Omzet: 1_000, HPP: 1_500}); got != want {
		t.Errorf("TB = %+v, want %+v", got, want)
	}
	if tot := Jumlahkan(baris); tot.LabaKotor != 30_500-24_400+1_000-1_500 {
		t.Errorf("total laba kotor = %d", tot.LabaKotor)
	}

	// Harga beli produk berubah setelah transaksi: laporan memakai snapshot item (harga 9999 diabaikan).
	if _, err := db.Exec(`UPDATE produk SET harga_beli = 1`); err != nil {
		t.Fatal(err)
	}
	if again, err := s.Ringkas(ctx, k); err != nil || again[0].HPP != want.HPP {
		t.Errorf("HPP harus snapshot: %+v %v", again, err)
	}

	// Filter cabang dan cabang tak ada.
	if one, err := s.Ringkas(ctx, Kueri{Mulai: k.Mulai, Akhir: k.Akhir, CabangID: &tb}); err != nil || len(one) != 1 || one[0].Omzet != 1_000 {
		t.Errorf("filter TB: %+v %v", one, err)
	}
	ghost := int64(999_999)
	if _, err := s.Ringkas(ctx, Kueri{Mulai: k.Mulai, Akhir: k.Akhir, CabangID: &ghost}); !errors.Is(err, ErrCabangTidakAda) {
		t.Errorf("cabang tak ada: err = %v", err)
	}

	// Periode tanpa transaksi: semua cabang tetap muncul dengan nol.
	sepi := Kueri{Mulai: time.Date(2024, 1, 1, 0, 0, 0, 0, wib).UTC(), Akhir: time.Date(2024, 2, 1, 0, 0, 0, 0, wib).UTC()}
	if kosong, err := s.Ringkas(ctx, sepi); err != nil || len(kosong) != 2 || kosong[0].Angka != (Angka{}) || kosong[1].Angka != (Angka{}) {
		t.Errorf("periode kosong: %+v %v", kosong, err)
	}
}
