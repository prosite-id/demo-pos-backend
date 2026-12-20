package migrasi

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestDaftarUpUrutDanHanyaUp(t *testing.T) {
	fsys := fstest.MapFS{
		"0002_b.up.sql":   {Data: []byte("SELECT 2;")},
		"0001_a.up.sql":   {Data: []byte("SELECT 1;")},
		"0001_a.down.sql": {Data: []byte("SELECT 0;")},
		"catatan.txt":     {Data: []byte("x")},
	}
	got, err := DaftarUp(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Versi != "0001_a" || got[1].Versi != "0002_b" || got[0].SQL != "SELECT 1;" {
		t.Fatalf("daftar tidak sesuai: %+v", got)
	}
}

func TestDaftarUpFSBawaanMemuatSkemaAwal(t *testing.T) {
	got, err := DaftarUp(FS)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 || got[0].Versi != strings.TrimSuffix(berkasUp, sufiksUp) {
		t.Fatalf("migrasi awal tidak ditemukan: %+v", got)
	}
}

// Butuh database KOSONG yang boleh dihapus isinya (sama seperti TestMigrasiDiPostgres).
func TestTerapkanIdempotenDiPostgres(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL tidak diisi")
	}
	db, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	t.Cleanup(func() {
		down, err := FS.ReadFile(berkasDown)
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := db.ExecContext(ctx, string(down)); err != nil {
			t.Error(err)
		}
		_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS schema_migrations")
	})
	pertama, err := Terapkan(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if len(pertama) == 0 {
		t.Fatal("migrasi pertama harus menerapkan skema")
	}
	kedua, err := Terapkan(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if len(kedua) != 0 {
		t.Fatalf("pemanggilan kedua tidak boleh menerapkan ulang: %v", kedua)
	}
}
