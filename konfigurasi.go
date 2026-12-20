package main

import (
	"fmt"
	"net/url"
	"strings"
)

// Nilai APP_ENV yang dikenal. Kosong dianggap pengembangan lokal.
const (
	envPengembangan = "development"
	envStaging      = "staging"
	envProduksi     = "production"
)

// konfigurasi adalah pengaturan server yang dibaca dari environment (nama variabel ada di .env.example).
type konfigurasi struct {
	Env         string
	Addr        string
	DatabaseURL string
	AuthSecret  string
	TrustXFF    bool
}

// terkelola true untuk staging/produksi: environment yang dipakai bersama dan harus aman secara bawaan.
func (k konfigurasi) terkelola() bool { return k.Env != envPengembangan }

// muatKonfigurasi membaca dan memvalidasi konfigurasi. Di staging/produksi koneksi database tanpa TLS
// (sslmode=disable) ditolak kecuali DATABASE_TLS_OPSIONAL=true (mis. database di jaringan privat yang sama).
func muatKonfigurasi(getenv func(string) string) (konfigurasi, error) {
	k := konfigurasi{
		Env:         strings.ToLower(strings.TrimSpace(getenv("APP_ENV"))),
		Addr:        getenv("ADDR"),
		DatabaseURL: getenv("DATABASE_URL"),
		AuthSecret:  getenv("AUTH_SECRET"),
		TrustXFF:    strings.EqualFold(getenv("TRUST_X_FORWARDED_FOR"), "true"),
	}
	switch k.Env {
	case "":
		k.Env = envPengembangan
	case envPengembangan, envStaging, envProduksi:
	default:
		return k, fmt.Errorf("APP_ENV %q tidak dikenal (pakai development, staging, atau production)", k.Env)
	}
	if k.Addr == "" {
		k.Addr = ":8080"
	}
	if k.DatabaseURL == "" {
		return k, fmt.Errorf("DATABASE_URL wajib diisi")
	}
	if k.terkelola() && !strings.EqualFold(getenv("DATABASE_TLS_OPSIONAL"), "true") && tanpaTLS(k.DatabaseURL) {
		return k, fmt.Errorf("DATABASE_URL memakai sslmode=disable di %s; aktifkan TLS atau set DATABASE_TLS_OPSIONAL=true", k.Env)
	}
	return k, nil
}

// tanpaTLS true bila URL PostgreSQL secara eksplisit mematikan TLS.
func tanpaTLS(dsn string) bool {
	u, err := url.Parse(dsn)
	if err != nil {
		return false
	}
	return u.Query().Get("sslmode") == "disable"
}
