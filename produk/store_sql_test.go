package produk

import (
	"context"
	"database/sql"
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
	schema := fmt.Sprintf("t272_%d", time.Now().UnixNano())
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

func hitung(t *testing.T, db *sql.DB, query string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestStoreSQLBuatBanyak(t *testing.T) {
	db := siapkanDB(t)
	ctx := context.Background()
	s := StoreSQL{DB: db}
	for _, k := range []string{"TU", "TB"} {
		if _, err := db.Exec(`INSERT INTO cabang (kode, nama) VALUES ($1, $1)`, k); err != nil {
			t.Fatal(err)
		}
	}

	kembar, err := s.BuatBanyak(ctx, []Baru{
		{Barcode: "111", Nama: "A", Satuan: "pcs", HargaBeli: 1, HargaJual: 2, StokMinimum: 5},
		{Barcode: "222", Nama: "B", Satuan: "pcs", HargaBeli: 1, HargaJual: 2},
	})
	if err != nil || len(kembar) != 0 {
		t.Fatalf("kembar=%v err=%v", kembar, err)
	}
	if n := hitung(t, db, `SELECT count(*) FROM produk`); n != 2 {
		t.Errorf("produk = %d, want 2", n)
	}
	if n := hitung(t, db, `SELECT count(*) FROM produk_cabang WHERE stok = 0`); n != 4 {
		t.Errorf("produk_cabang = %d, want 4 (2 produk x 2 cabang)", n)
	}
	if n := hitung(t, db, `SELECT stok_minimum FROM produk_cabang pc JOIN produk p ON p.id = pc.produk_id WHERE p.barcode = '111' LIMIT 1`); n != 5 {
		t.Errorf("stok_minimum = %d, want 5", n)
	}

	// Satu barcode bentrok membatalkan seluruh kelompok, termasuk baris yang valid.
	kembar, err = s.BuatBanyak(ctx, []Baru{
		{Barcode: "333", Nama: "C", Satuan: "pcs", HargaJual: 2},
		{Barcode: "111", Nama: "Bentrok", Satuan: "pcs", HargaJual: 2},
	})
	if err != nil || len(kembar) != 1 || kembar[0] != "111" {
		t.Fatalf("kembar=%v err=%v", kembar, err)
	}
	if n := hitung(t, db, `SELECT count(*) FROM produk`); n != 2 {
		t.Errorf("produk = %d, want 2 (impor harus dibatalkan)", n)
	}
	if n := hitung(t, db, `SELECT count(*) FROM produk_cabang`); n != 4 {
		t.Errorf("produk_cabang = %d, want 4", n)
	}
}
