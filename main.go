package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // mendaftarkan driver database/sql "pgx"

	"app/auth"
	"app/backup"
	"app/laporan"
	"app/migrasi"
	"app/pembatalan"
	"app/pembelian"
	"app/penjualan"
	"app/produk"
)

// driverDB adalah nama driver database/sql untuk PostgreSQL (didaftarkan oleh impor pgx di atas).
const driverDB = "pgx"

func healthHandler(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

// newMux memasang /health, endpoint autentikasi (/api/login, /api/me), API master produk (/api/produk),
// API transaksi penjualan (/api/cabang/{id}/transaksi), API void/refund (/api/cabang/{id}/pembatalan),
// API supplier, PO, dan penerimaan barang (/api/supplier, /api/cabang/{id}/po),
// serta laporan omzet, HPP, dan laba kotor (/api/laporan/laba).
// Endpoint bisnis berikutnya wajib dibungkus l.Wajib / l.WajibCabang.
func newMux(l *auth.Layanan, ps produk.Store, js penjualan.Store, bs pembatalan.Store, ms pembelian.Store, rs laporan.Store) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", healthHandler)
	l.Daftarkan(mux)
	produk.Daftarkan(mux, l, ps)
	penjualan.Daftarkan(mux, l, js)
	pembatalan.Daftarkan(mux, l, bs)
	pembelian.Daftarkan(mux, l, ms)
	laporan.Daftarkan(mux, l, rs)
	return mux
}

// bukaDB membuka koneksi PostgreSQL dan memastikan database terjangkau.
func bukaDB(url string) (*sql.DB, error) {
	db, err := sql.Open(driverDB, url)
	if err != nil {
		return nil, fmt.Errorf("DATABASE_URL: %w", err)
	}
	ctx, batal := context.WithTimeout(context.Background(), 10*time.Second)
	defer batal()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("database tidak terjangkau: %w", err)
	}
	return db, nil
}

// migrasiDB menerapkan migrasi skema yang belum berjalan (perintah `app migrate`).
func migrasiDB(k konfigurasi) error {
	db, err := bukaDB(k.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx, batal := context.WithTimeout(context.Background(), 2*time.Minute)
	defer batal()
	baru, err := migrasi.Terapkan(ctx, db)
	if err != nil {
		return err
	}
	log.Printf("migrasi selesai (%s): %d baru diterapkan %v", k.Env, len(baru), baru)
	return nil
}

// backupDB menjalankan perintah `app backup` (sekali) atau `app backup-berkala` (terus sampai SIGTERM/SIGINT).
// Keduanya hanya butuh APP_ENV, DATABASE_URL, dan BACKUP_DIR (plus pg_dump di PATH), tanpa AUTH_SECRET.
func backupDB(k konfigurasi, berkala bool) error {
	kb, err := backup.DariEnv(os.Getenv)
	if err != nil {
		return err
	}
	kb.DatabaseURL = k.DatabaseURL
	p, err := backup.Baru(kb)
	if err != nil {
		return err
	}
	ctx, berhenti := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer berhenti()
	if berkala {
		log.Printf("backup berkala (env %s): setiap %s, simpan %d hari di %s", k.Env, kb.Interval, kb.RetensiHari, kb.Dir)
		return p.Berkala(ctx)
	}
	berkas, err := p.Sekali(ctx)
	if err != nil {
		return err
	}
	log.Printf("backup selesai (%s): %s", k.Env, berkas)
	return nil
}

func jalankan(args []string) error {
	k, err := muatKonfigurasi(os.Getenv)
	if err != nil {
		return err
	}
	if len(args) > 0 {
		if args[0] == "migrate" {
			// Job migrasi tidak memakai AUTH_SECRET sehingga tidak mewajibkannya.
			return migrasiDB(k)
		}
		switch args[0] {
		case "backup":
			return backupDB(k, false)
		case "backup-berkala":
			return backupDB(k, true)
		}
		return fmt.Errorf("perintah %q tidak dikenal (pakai: migrate, backup, backup-berkala)", args[0])
	}
	// Rahasia divalidasi sebelum menyentuh database agar salah konfigurasi gagal cepat.
	penanda, err := auth.NewPenanda(k.AuthSecret)
	if err != nil {
		return fmt.Errorf("AUTH_SECRET: %w", err)
	}
	db, err := bukaDB(k.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	opsi := auth.Opsi{}
	if k.TrustXFF {
		opsi.IPKlien = auth.IPDariXForwardedFor
	}
	l, err := auth.NewLayanan(auth.StoreSQL{DB: db}, penanda, opsi)
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: k.Addr, Handler: newCompatHandler(db, l, newMux(l, produk.StoreSQL{DB: db}, penjualan.StoreSQL{DB: db}, pembatalan.StoreSQL{DB: db}, pembelian.StoreSQL{DB: db}, laporan.StoreSQL{DB: db})), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second}

	// Berhenti dengan anggun pada SIGTERM/SIGINT (deploy ulang) agar request berjalan sempat selesai.
	sinyal, berhenti := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer berhenti()
	galat := make(chan error, 1)
	go func() { galat <- srv.ListenAndServe() }()
	log.Printf("mendengarkan di %s (env %s)", k.Addr, k.Env)
	select {
	case err := <-galat:
		return err
	case <-sinyal.Done():
	}
	log.Print("menerima sinyal berhenti, menutup server")
	ctx, batal := context.WithTimeout(context.Background(), 20*time.Second)
	defer batal()
	return srv.Shutdown(ctx)
}

func main() {
	if err := jalankan(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}
