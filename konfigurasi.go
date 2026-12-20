package main

import (
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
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

// muatKonfigurasi membaca dan memvalidasi konfigurasi. Di staging/produksi koneksi database yang tidak
// memaksa TLS ditolak kecuali DATABASE_TLS_OPSIONAL=true (mis. database di jaringan privat yang sama).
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
	if k.terkelola() && !strings.EqualFold(getenv("DATABASE_TLS_OPSIONAL"), "true") {
		if err := pastikanTLS(k.DatabaseURL); err != nil {
			return k, fmt.Errorf("%w (env %s)", err, k.Env)
		}
	}
	return k, nil
}

// pastikanTLS menolak DSN (URL maupun key=value, termasuk bawaan PGSSLMODE) yang tidak memaksa TLS.
// Hanya sslmode require/verify-ca/verify-full yang lolos: disable tidak memakai TLS, sedangkan allow dan
// prefer (bawaan bila sslmode kosong) punya fallback ke plaintext sehingga tampak di Fallbacks.
func pastikanTLS(dsn string) error {
	cfg, err := pgconn.ParseConfig(dsn)
	if err != nil {
		// Galat pgx sudah menyamarkan kata sandi.
		return fmt.Errorf("DATABASE_URL tidak valid: %w", err)
	}
	if cfg.TLSConfig == nil || len(cfg.Fallbacks) > 0 {
		return fmt.Errorf("DATABASE_URL tidak memaksa TLS; pakai sslmode=require, verify-ca, atau verify-full (atau set DATABASE_TLS_OPSIONAL=true)")
	}
	return nil
}
