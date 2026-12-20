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
)

// driverDB adalah nama driver database/sql untuk PostgreSQL (didaftarkan oleh impor pgx di atas).
const driverDB = "pgx"

func healthHandler(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

// newMux memasang /health dan endpoint autentikasi (/api/login, /api/me).
// Endpoint bisnis berikutnya wajib dibungkus l.Wajib / l.WajibCabang.
func newMux(l *auth.Layanan) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", healthHandler)
	l.Daftarkan(mux)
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
	srv := &http.Server{Addr: addr, Handler: newMux(l), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second}
	log.Printf("mendengarkan di %s", addr)
	return srv.ListenAndServe()
}

func main() {
	if err := jalankan(); err != nil {
		log.Fatal(err)
	}
}
