package pembelian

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
	schema := fmt.Sprintf("t266_%d", time.Now().UnixNano())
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

func TestStoreSQLPembelian(t *testing.T) {
	db := siapkanDB(t)
	ctx := context.Background()
	s := StoreSQL{DB: db}

	cabang := ambilAngka(t, db, `INSERT INTO cabang (kode, nama) VALUES ('TU', 'Toko Utama') RETURNING id`)
	cabangLain := ambilAngka(t, db, `INSERT INTO cabang (kode, nama) VALUES ('TB', 'Toko Baru') RETURNING id`)
	kepala := ambilAngka(t, db,
		`INSERT INTO pengguna (nama_pengguna, nama_lengkap, kata_sandi_hash, pin_hash, peran, cabang_id)
		 VALUES ('budi.kepala', 'Budi', 'x', 'x', 'kepala_toko', $1) RETURNING id`, cabang)
	p1 := ambilAngka(t, db, `INSERT INTO produk (barcode, nama, harga_beli, harga_jual) VALUES ('111', 'Indomie', 2800, 3500) RETURNING id`)
	p2 := ambilAngka(t, db, `INSERT INTO produk (barcode, nama, harga_beli, harga_jual) VALUES ('222', 'Teh Botol', 3900, 5000) RETURNING id`)
	sup, err := s.BuatSupplier(ctx, DataSupplier{Nama: "CV Sumber Rejeki", Telepon: "0318881234"})
	if err != nil {
		t.Fatal(err)
	}
	waktu := time.Now()
	pesanan := func(cabangID int64) Pesanan {
		return Pesanan{CabangID: cabangID, SupplierID: sup.ID, PembuatID: kepala, Waktu: waktu,
			Item: []ItemPesanan{{ProdukID: p2, Qty: 5, HargaBeli: 4100}, {ProdukID: p1, Qty: 10, HargaBeli: 3000}}}
	}

	if _, err := s.BuatPO(ctx, pesanan(999_999)); !errors.Is(err, ErrCabangTidakAda) {
		t.Errorf("cabang tak ada: err = %v, want ErrCabangTidakAda", err)
	}

	po, err := s.BuatPO(ctx, pesanan(cabang))
	if err != nil {
		t.Fatal(err)
	}
	if want := NomorPO("TU", waktu, 1); po.Nomor != want || po.Total != 5*4100+10*3000 || po.Status != StatusMenunggu {
		t.Errorf("PO pertama: nomor %q (want %q), total %d, status %s", po.Nomor, want, po.Total, po.Status)
	}
	if po2, err := s.BuatPO(ctx, pesanan(cabang)); err != nil || po2.Nomor != NomorPO("TU", waktu, 2) {
		t.Errorf("PO kedua: %+v %v", po2, err)
	}
	if _, err := s.AmbilPO(ctx, cabangLain, po.ID); !errors.Is(err, ErrPOTidakAda) {
		t.Errorf("PO milik cabang lain: err = %v, want ErrPOTidakAda", err)
	}
	if got, err := s.AmbilPO(ctx, cabang, po.ID); err != nil || len(got.Item) != 2 || got.SupplierNama != sup.Nama {
		t.Errorf("AmbilPO: %+v %v", got, err)
	}

	// Penerimaan sebagian: baris produk_cabang dibuat, stok naik, mutasi tercatat, harga beli = harga PO.
	terima := func(qty1, qty2 int) (*HasilPenerimaan, error) {
		var item []ItemTerima
		if qty1 > 0 {
			item = append(item, ItemTerima{ProdukID: p1, Qty: qty1})
		}
		if qty2 > 0 {
			item = append(item, ItemTerima{ProdukID: p2, Qty: qty2})
		}
		return s.Terima(ctx, Penerimaan{CabangID: cabang, POID: po.ID, PenerimaID: kepala, Waktu: waktu, Item: item})
	}
	h, err := terima(4, 0)
	if err != nil || h.StatusPO != StatusDiterimaSebagian || h.Item[0].StokSetelah != 4 {
		t.Fatalf("terima sebagian: %+v %v", h, err)
	}
	stok := func(produk int64) int64 {
		return ambilAngka(t, db, `SELECT stok FROM produk_cabang WHERE cabang_id = $1 AND produk_id = $2`, cabang, produk)
	}
	if stok(p1) != 4 {
		t.Errorf("stok p1 = %d, want 4", stok(p1))
	}
	if n := ambilAngka(t, db, `SELECT count(*) FROM mutasi_stok WHERE jenis = 'penerimaan_po' AND penerimaan_id = $1 AND qty = 4 AND stok_setelah = 4`, h.ID); n != 1 {
		t.Errorf("mutasi penerimaan_po = %d, want 1", n)
	}
	if got := ambilAngka(t, db, `SELECT harga_beli FROM produk WHERE id = $1`, p1); got != 3000 {
		t.Errorf("harga_beli p1 = %d, want 3000", got)
	}
	if got := ambilAngka(t, db, `SELECT harga_beli FROM produk WHERE id = $1`, p2); got != 3900 {
		t.Errorf("harga_beli p2 berubah sebelum diterima: %d", got)
	}
	if got := ambilAngka(t, db, `SELECT qty_diterima FROM po_item WHERE po_id = $1 AND produk_id = $2`, po.ID, p1); got != 4 {
		t.Errorf("qty_diterima p1 = %d, want 4", got)
	}

	// Melebihi sisa ditolak tanpa efek samping.
	if _, err := terima(7, 0); !errors.Is(err, ErrQtyMelebihiSisa) {
		t.Errorf("melebihi sisa: err = %v", err)
	}
	if stok(p1) != 4 || ambilAngka(t, db, `SELECT count(*) FROM mutasi_stok`) != 1 {
		t.Error("penerimaan yang ditolak mengubah stok/mutasi")
	}
	if _, err := s.BatalkanPO(ctx, cabang, po.ID); !errors.Is(err, ErrPOTidakBisaBatal) {
		t.Errorf("batal PO diterima sebagian: err = %v", err)
	}

	// Sisa diterima: PO selesai; produk p2 baru punya baris stok di sini.
	h, err = terima(6, 5)
	if err != nil || h.StatusPO != StatusDiterima {
		t.Fatalf("terima sisa: %+v %v", h, err)
	}
	if stok(p1) != 10 || stok(p2) != 5 {
		t.Errorf("stok akhir p1=%d p2=%d, want 10 dan 5", stok(p1), stok(p2))
	}
	if got := ambilAngka(t, db, `SELECT harga_beli FROM produk WHERE id = $1`, p2); got != 4100 {
		t.Errorf("harga_beli p2 = %d, want 4100", got)
	}
	if _, err := terima(1, 0); !errors.Is(err, ErrPOSudahSelesai) {
		t.Errorf("terima PO selesai: err = %v", err)
	}
	// Cabang lain tidak bisa menerima PO cabang ini.
	if _, err := s.Terima(ctx, Penerimaan{CabangID: cabangLain, POID: po.ID, PenerimaID: kepala, Waktu: waktu,
		Item: []ItemTerima{{ProdukID: p1, Qty: 1}}}); !errors.Is(err, ErrPOTidakAda) {
		t.Errorf("terima lintas cabang: err = %v", err)
	}

	// Pembatalan PO yang masih menunggu.
	baru, err := s.BuatPO(ctx, pesanan(cabang))
	if err != nil {
		t.Fatal(err)
	}
	if b, err := s.BatalkanPO(ctx, cabang, baru.ID); err != nil || b.Status != StatusBatal {
		t.Errorf("batal: %+v %v", b, err)
	}
	if daftar, err := s.DaftarPO(ctx, cabang, StatusBatal); err != nil || len(daftar) != 1 {
		t.Errorf("daftar batal: %d %v", len(daftar), err)
	}
}
