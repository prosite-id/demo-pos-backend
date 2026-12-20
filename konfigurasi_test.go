package main

import (
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestMuatKonfigurasiTidakMembocorkanKataSandi(t *testing.T) {
	t.Setenv("PGSSLMODE", "")
	for _, dsn := range []string{"postgres://u:rahasiaku@db/pos?sslmode=bogus", "postgres://u:rahasiaku@db/pos?sslmode=disable"} {
		_, err := muatKonfigurasi(env(map[string]string{"APP_ENV": "production", "DATABASE_URL": dsn}))
		if err == nil || strings.Contains(err.Error(), "rahasiaku") {
			t.Errorf("galat harus ada dan tanpa kata sandi, got %v", err)
		}
	}
}

func TestMuatKonfigurasi(t *testing.T) {
	t.Setenv("PGSSLMODE", "") // pgx ikut membaca PGSSLMODE; kosongkan agar test deterministik
	const dbTLS = "postgres://u:p@db:5432/pos?sslmode=require"
	for _, c := range []struct {
		nama    string
		env     map[string]string
		wantEnv string
		wantErr string
	}{
		{"bawaan pengembangan", map[string]string{"DATABASE_URL": "postgres://u:p@localhost/pos?sslmode=disable"}, envPengembangan, ""},
		{"staging dengan TLS", map[string]string{"APP_ENV": "Staging", "DATABASE_URL": dbTLS}, envStaging, ""},
		{"produksi dengan TLS", map[string]string{"APP_ENV": "production", "DATABASE_URL": dbTLS}, envProduksi, ""},
		{"env asing", map[string]string{"APP_ENV": "prod", "DATABASE_URL": dbTLS}, "", "APP_ENV"},
		{"database kosong", map[string]string{"APP_ENV": "production"}, "", "DATABASE_URL"},
		{"produksi verify-full", map[string]string{"APP_ENV": "production", "DATABASE_URL": "postgres://u:p@db/pos?sslmode=verify-full"}, envProduksi, ""},
		{"produksi verify-ca key=value", map[string]string{"APP_ENV": "production", "DATABASE_URL": "host=db user=u password=p dbname=pos sslmode=verify-ca"}, envProduksi, ""},
		{"produksi require key=value", map[string]string{"APP_ENV": "production", "DATABASE_URL": "host=db user=u password=p dbname=pos sslmode=require"}, envProduksi, ""},
		{"produksi disable ditolak", map[string]string{"APP_ENV": "production", "DATABASE_URL": "postgres://u:p@db/pos?sslmode=disable"}, "", "tidak memaksa TLS"},
		{"staging disable ditolak", map[string]string{"APP_ENV": "staging", "DATABASE_URL": "postgres://u:p@db/pos?sslmode=disable"}, "", "tidak memaksa TLS"},
		{"produksi sslmode kosong (prefer) ditolak", map[string]string{"APP_ENV": "production", "DATABASE_URL": "postgres://u:p@db/pos"}, "", "tidak memaksa TLS"},
		{"produksi prefer ditolak", map[string]string{"APP_ENV": "production", "DATABASE_URL": "postgres://u:p@db/pos?sslmode=prefer"}, "", "tidak memaksa TLS"},
		{"produksi allow ditolak", map[string]string{"APP_ENV": "production", "DATABASE_URL": "postgres://u:p@db/pos?sslmode=allow"}, "", "tidak memaksa TLS"},
		{"key=value disable ditolak", map[string]string{"APP_ENV": "production", "DATABASE_URL": "host=db user=u password=p dbname=pos sslmode=disable"}, "", "tidak memaksa TLS"},
		{"key=value tanpa sslmode ditolak", map[string]string{"APP_ENV": "staging", "DATABASE_URL": "host=db user=u password=p dbname=pos"}, "", "tidak memaksa TLS"},
		{"DSN tak bisa di-parse ditolak", map[string]string{"APP_ENV": "production", "DATABASE_URL": "bukan dsn sama sekali"}, "", "tidak valid"},
		{"sslmode tak dikenal ditolak", map[string]string{"APP_ENV": "production", "DATABASE_URL": "postgres://u:p@db/pos?sslmode=bogus"}, "", "tidak valid"},
		{"tanpa TLS diizinkan eksplisit", map[string]string{"APP_ENV": "production", "DATABASE_TLS_OPSIONAL": "true", "DATABASE_URL": "postgres://u:p@db/pos?sslmode=disable"}, envProduksi, ""},
	} {
		t.Run(c.nama, func(t *testing.T) {
			k, err := muatKonfigurasi(env(c.env))
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("want error berisi %q, got %v", c.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if k.Env != c.wantEnv {
				t.Errorf("Env = %q, want %q", k.Env, c.wantEnv)
			}
			if k.Addr != ":8080" {
				t.Errorf("Addr = %q, want :8080", k.Addr)
			}
		})
	}
}

func TestMuatKonfigurasiMembacaNilaiLain(t *testing.T) {
	k, err := muatKonfigurasi(env(map[string]string{
		"DATABASE_URL": "postgres://u:p@localhost/pos", "ADDR": ":9000", "AUTH_SECRET": "rahasia", "TRUST_X_FORWARDED_FOR": "TRUE",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if k.Addr != ":9000" || k.AuthSecret != "rahasia" || !k.TrustXFF {
		t.Errorf("konfigurasi tidak terbaca: %+v", k)
	}
}
