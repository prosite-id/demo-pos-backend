package main

import (
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestMuatKonfigurasi(t *testing.T) {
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
		{"produksi tanpa TLS ditolak", map[string]string{"APP_ENV": "production", "DATABASE_URL": "postgres://u:p@db/pos?sslmode=disable"}, "", "sslmode=disable"},
		{"staging tanpa TLS ditolak", map[string]string{"APP_ENV": "staging", "DATABASE_URL": "postgres://u:p@db/pos?sslmode=disable"}, "", "sslmode=disable"},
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
