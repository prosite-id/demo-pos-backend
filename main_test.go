package main

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"app/auth"
	"app/laporan"
	"app/pembatalan"
	"app/pembelian"
	"app/penjualan"
	"app/produk"
)

func TestHealthHandler(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	healthHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
}

type storeKosong struct{}

func (storeKosong) PenggunaByNama(context.Context, string) (*auth.Pengguna, error) {
	return nil, auth.ErrTidakDitemukan
}
func (storeKosong) PenggunaByID(context.Context, int64) (*auth.Pengguna, error) {
	return nil, auth.ErrTidakDitemukan
}

func TestNewMuxMemasangAutentikasi(t *testing.T) {
	penanda, err := auth.NewPenanda(strings.Repeat("r", auth.MinPanjangRahasia))
	if err != nil {
		t.Fatal(err)
	}
	l, err := auth.NewLayanan(storeKosong{}, penanda, auth.Opsi{Iterasi: 10})
	if err != nil {
		t.Fatal(err)
	}
	mux := newMux(l, produk.StoreSQL{}, penjualan.StoreSQL{}, pembatalan.StoreSQL{}, pembelian.StoreSQL{}, laporan.StoreSQL{})
	for _, c := range []struct {
		metode, path, body string
		want               int
	}{
		{"GET", "/health", "", 200},
		{"GET", "/api/me", "", 401},
		{"POST", "/api/login", `{"nama_pengguna":"tidak.ada","kata_sandi":"x"}`, 401},
		{"POST", "/api/login", `{}`, 400},
		{"GET", "/api/produk", "", 401},
		{"POST", "/api/produk", `{}`, 401},
		{"GET", "/api/cabang/1/produk", "", 401},
		{"POST", "/api/cabang/1/transaksi", `{}`, 401},
		{"POST", "/api/cabang/1/transaksi/1/pembatalan", `{}`, 401},
		{"GET", "/api/cabang/1/pembatalan", "", 401},
		{"POST", "/api/cabang/1/pembatalan/1/putusan", `{}`, 401},
		{"POST", "/api/supplier", `{}`, 401},
		{"GET", "/api/supplier", "", 401},
		{"POST", "/api/cabang/1/po", `{}`, 401},
		{"POST", "/api/cabang/1/po/1/penerimaan", `{}`, 401},
		{"GET", "/api/laporan/laba?dari=2025-05-01&sampai=2025-05-31", "", 401},
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(c.metode, c.path, strings.NewReader(c.body)))
		if rec.Code != c.want {
			t.Errorf("%s %s: got %d, want %d", c.metode, c.path, rec.Code, c.want)
		}
	}
}

func TestDriverPgxTerdaftar(t *testing.T) {
	db, err := sql.Open(driverDB, "postgres://u:p@127.0.0.1:1/db")
	if err != nil {
		t.Fatalf("driver %q harus terdaftar: %v", driverDB, err)
	}
	_ = db.Close()
}

func TestJalankanMenolakRahasiaKosong(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("AUTH_SECRET", "")
	t.Setenv("DATABASE_URL", "postgres://u:p@127.0.0.1:1/db")
	err := jalankan(nil)
	if err == nil || !strings.Contains(err.Error(), "AUTH_SECRET") {
		t.Fatalf("AUTH_SECRET kosong harus ditolak, got %v", err)
	}
}

func TestMigrateTidakButuhRahasia(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("AUTH_SECRET", "")
	t.Setenv("DATABASE_URL", "postgres://u:p@127.0.0.1:1/db")
	err := jalankan([]string{"migrate"})
	// Gagal karena database tidak terjangkau, bukan karena AUTH_SECRET kosong.
	if err == nil || strings.Contains(err.Error(), "AUTH_SECRET") {
		t.Fatalf("migrate tidak boleh mensyaratkan AUTH_SECRET, got %v", err)
	}
}

func TestBackupTidakButuhRahasiaTapiButuhBackupDir(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("AUTH_SECRET", "")
	t.Setenv("DATABASE_URL", "postgres://u:p@127.0.0.1:1/db")
	t.Setenv("BACKUP_DIR", "")
	for _, perintah := range []string{"backup", "backup-berkala"} {
		err := jalankan([]string{perintah})
		if err == nil || !strings.Contains(err.Error(), "BACKUP_DIR") || strings.Contains(err.Error(), "AUTH_SECRET") {
			t.Errorf("%s: harus gagal karena BACKUP_DIR kosong, bukan AUTH_SECRET, got %v", perintah, err)
		}
	}
}

func TestBackupGagalCepatBilaPgDumpTidakAda(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("DATABASE_URL", "postgres://u:p@127.0.0.1:1/db")
	t.Setenv("BACKUP_DIR", t.TempDir())
	t.Setenv("PATH", t.TempDir()) // tanpa pg_dump
	err := jalankan([]string{"backup"})
	if err == nil || !strings.Contains(err.Error(), "pg_dump") {
		t.Fatalf("pg_dump tidak ada harus gagal jelas, got %v", err)
	}
}

func TestJalankanMenolakPerintahTidakDikenal(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("AUTH_SECRET", strings.Repeat("r", auth.MinPanjangRahasia))
	t.Setenv("DATABASE_URL", "postgres://u:p@127.0.0.1:1/db")
	err := jalankan([]string{"hapus"})
	if err == nil || !strings.Contains(err.Error(), "tidak dikenal") {
		t.Fatalf("perintah asing harus ditolak, got %v", err)
	}
}
