package migrasi

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"sort"
	"strings"
)

// kunciAdvisory adalah kunci pg_advisory_lock agar dua instance tidak menerapkan migrasi bersamaan.
const kunciAdvisory = 7273001

const sufiksUp = ".up.sql"

// Migrasi adalah satu berkas *.up.sql; Versi adalah nama berkas tanpa sufiks (mis. "0001_skema_multi_cabang").
type Migrasi struct {
	Versi string
	SQL   string
}

// DaftarUp membaca semua berkas *.up.sql dari fsys, diurutkan berdasarkan nama.
func DaftarUp(fsys fs.FS) ([]Migrasi, error) {
	nama, err := fs.Glob(fsys, "*"+sufiksUp)
	if err != nil {
		return nil, err
	}
	sort.Strings(nama)
	out := make([]Migrasi, 0, len(nama))
	for _, n := range nama {
		b, err := fs.ReadFile(fsys, n)
		if err != nil {
			return nil, err
		}
		out = append(out, Migrasi{Versi: strings.TrimSuffix(n, sufiksUp), SQL: string(b)})
	}
	return out, nil
}

// Terapkan menjalankan migrasi dari FS yang belum tercatat di tabel schema_migrations, berurutan,
// masing-masing dalam satu transaksi. Aman dipanggil berulang dan dari beberapa instance sekaligus.
// Mengembalikan versi yang baru diterapkan.
func Terapkan(ctx context.Context, db *sql.DB) ([]string, error) {
	daftar, err := DaftarUp(FS)
	if err != nil {
		return nil, err
	}
	// Kunci advisory bersifat per sesi, jadi seluruh langkah memakai satu koneksi.
	c, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, "SELECT pg_advisory_lock($1)", kunciAdvisory); err != nil {
		return nil, fmt.Errorf("kunci migrasi: %w", err)
	}
	defer func() {
		_, _ = c.ExecContext(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", kunciAdvisory)
	}()

	if _, err := c.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		versi TEXT PRIMARY KEY,
		diterapkan_pada TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		return nil, fmt.Errorf("schema_migrations: %w", err)
	}
	var baru []string
	for _, m := range daftar {
		var ada bool
		if err := c.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE versi = $1)", m.Versi).Scan(&ada); err != nil {
			return baru, err
		}
		if ada {
			continue
		}
		tx, err := c.BeginTx(ctx, nil)
		if err != nil {
			return baru, err
		}
		if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
			_ = tx.Rollback()
			return baru, fmt.Errorf("migrasi %s: %w", m.Versi, err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations(versi) VALUES ($1)", m.Versi); err != nil {
			_ = tx.Rollback()
			return baru, fmt.Errorf("migrasi %s: %w", m.Versi, err)
		}
		if err := tx.Commit(); err != nil {
			return baru, fmt.Errorf("migrasi %s: %w", m.Versi, err)
		}
		baru = append(baru, m.Versi)
	}
	return baru, nil
}
