package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // mendaftarkan driver database/sql "pgx"

	"app/auth"
	"app/laporan"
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

func jalankan() error {
	penanda, err := auth.NewPenanda(os.Getenv("AUTH_SECRET"))
	if err != nil {
		return fmt.Errorf("AUTH_SECRET: %w", err)
	}
	db, err := sql.Open(driverDB, os.Getenv("DATABASE_URL"))
	if err != nil {
		return fmt.Errorf("DATABASE_URL: %w", err)
	}
	defer db.Close()
	ctx, batal := context.WithTimeout(context.Background(), 10*time.Second)
	defer batal()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("database tidak terjangkau: %w", err)
	}
	opsi := auth.Opsi{}
	if strings.EqualFold(os.Getenv("TRUST_X_FORWARDED_FOR"), "true") {
		opsi.IPKlien = auth.IPDariXForwardedFor
	}
	l, err := auth.NewLayanan(auth.StoreSQL{DB: db}, penanda, opsi)
	if err != nil {
		return err
	}
	addr := os.Getenv("ADDR")
	if addr == "" {
		addr = ":8080"
	}
	srv := &http.Server{Addr: addr, Handler: newMux(l, produk.StoreSQL{DB: db}, penjualan.StoreSQL{DB: db}, pembatalan.StoreSQL{DB: db}, pembelian.StoreSQL{DB: db}, laporan.StoreSQL{DB: db}), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second}
	log.Printf("mendengarkan di %s", addr)
	return srv.ListenAndServe()
}

func main() {
	if err := jalankan(); err != nil {
		log.Fatal(err)
	}
}
