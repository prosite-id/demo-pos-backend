package produk

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// Kode SQLSTATE PostgreSQL yang dipetakan ke error domain.
const (
	kodeUnik = "23505" // unique_violation
	kodeFK   = "23503" // foreign_key_violation
)

// StoreSQL mengimplementasikan Store di atas tabel produk dan produk_cabang (migrasi/0001).
type StoreSQL struct{ DB *sql.DB }

const kolomProduk = `id, barcode, nama, satuan, harga_beli, harga_jual, aktif, dibuat_pada, diubah_pada`

type pemindai interface{ Scan(dest ...any) error }

func pindaiProduk(row pemindai) (*Produk, error) {
	var (
		p         Produk
		hargaBeli int64
	)
	if err := row.Scan(&p.ID, &p.Barcode, &p.Nama, &p.Satuan, &hargaBeli, &p.HargaJual, &p.Aktif, &p.DibuatPada, &p.DiubahPada); err != nil {
		return nil, err
	}
	p.HargaBeli = &hargaBeli
	return &p, nil
}

func petakanError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTidakDitemukan
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case kodeUnik:
			return ErrBarcodeKembar
		case kodeFK:
			return ErrTidakDitemukan
		}
	}
	return fmt.Errorf("produk: %w", err)
}

// Buat menyimpan produk dan menyiapkan baris produk_cabang (stok 0) di semua cabang aktif, dalam satu
// transaksi, agar produk langsung bisa dijual dan dihitung stok minimumnya di setiap cabang.
func (s StoreSQL) Buat(ctx context.Context, b Baru) (*Produk, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("produk: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op setelah Commit
	p, err := pindaiProduk(tx.QueryRowContext(ctx,
		`INSERT INTO produk (barcode, nama, satuan, harga_beli, harga_jual) VALUES ($1, $2, $3, $4, $5) RETURNING `+kolomProduk,
		b.Barcode, b.Nama, b.Satuan, b.HargaBeli, b.HargaJual))
	if err != nil {
		return nil, petakanError(err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO produk_cabang (cabang_id, produk_id, stok_minimum) SELECT id, $1, $2 FROM cabang WHERE aktif`,
		p.ID, b.StokMinimum); err != nil {
		return nil, petakanError(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("produk: %w", err)
	}
	return p, nil
}

// BuatBanyak menyimpan semua produk beserta baris produk_cabang-nya dalam satu transaksi. Barcode yang sudah
// ada dilewati lewat ON CONFLICT DO NOTHING (transaksi tetap sehat) lalu seluruh transaksi dibatalkan.
func (s StoreSQL) BuatBanyak(ctx context.Context, bs []Baru) ([]string, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("produk: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op setelah Commit
	var kembar []string
	for _, b := range bs {
		var id int64
		err := tx.QueryRowContext(ctx,
			`INSERT INTO produk (barcode, nama, satuan, harga_beli, harga_jual) VALUES ($1, $2, $3, $4, $5)
			 ON CONFLICT (barcode) DO NOTHING RETURNING id`,
			b.Barcode, b.Nama, b.Satuan, b.HargaBeli, b.HargaJual).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			kembar = append(kembar, b.Barcode)
			continue
		}
		if err != nil {
			return nil, petakanError(err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO produk_cabang (cabang_id, produk_id, stok_minimum) SELECT id, $1, $2 FROM cabang WHERE aktif`,
			id, b.StokMinimum); err != nil {
			return nil, petakanError(err)
		}
	}
	if len(kembar) > 0 {
		return kembar, nil
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("produk: %w", err)
	}
	return nil, nil
}

func (s StoreSQL) Ubah(ctx context.Context, id int64, u Perubahan) (*Produk, error) {
	p, err := pindaiProduk(s.DB.QueryRowContext(ctx,
		`UPDATE produk SET barcode = COALESCE($2, barcode), nama = COALESCE($3, nama), satuan = COALESCE($4, satuan),
		 harga_beli = COALESCE($5, harga_beli), harga_jual = COALESCE($6, harga_jual), aktif = COALESCE($7, aktif),
		 diubah_pada = now() WHERE id = $1 RETURNING `+kolomProduk,
		id, u.Barcode, u.Nama, u.Satuan, u.HargaBeli, u.HargaJual, u.Aktif))
	if err != nil {
		return nil, petakanError(err)
	}
	return p, nil
}

func (s StoreSQL) Ambil(ctx context.Context, id int64) (*Produk, error) {
	p, err := pindaiProduk(s.DB.QueryRowContext(ctx, `SELECT `+kolomProduk+` FROM produk WHERE id = $1`, id))
	if err != nil {
		return nil, petakanError(err)
	}
	return p, nil
}

func (s StoreSQL) AmbilBarcode(ctx context.Context, barcode string) (*Produk, error) {
	p, err := pindaiProduk(s.DB.QueryRowContext(ctx, `SELECT `+kolomProduk+` FROM produk WHERE barcode = $1`, barcode))
	if err != nil {
		return nil, petakanError(err)
	}
	return p, nil
}

// escapeLike menetralkan wildcard LIKE pada masukan pengguna (ESCAPE '\').
var escapeLike = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// kondisi menambahkan filter q/aktif ke daftar WHERE; kolom diberi awalan alias tabel produk.
func kondisi(f Filter, where []string, args []any) ([]string, []any) {
	if f.Q != "" {
		args = append(args, f.Q, "%"+escapeLike.Replace(f.Q)+"%")
		n := len(args)
		where = append(where, fmt.Sprintf(`(p.barcode = $%d OR p.nama ILIKE $%d ESCAPE '\')`, n-1, n))
	}
	if f.Aktif != nil {
		args = append(args, *f.Aktif)
		where = append(where, "p.aktif = $"+strconv.Itoa(len(args)))
	}
	return where, args
}

func (s StoreSQL) Daftar(ctx context.Context, f Filter) ([]Produk, error) {
	where, args := kondisi(f, []string{"TRUE"}, nil)
	args = append(args, f.Limit, f.Offset)
	rows, err := s.DB.QueryContext(ctx,
		`SELECT p.id, p.barcode, p.nama, p.satuan, p.harga_beli, p.harga_jual, p.aktif, p.dibuat_pada, p.diubah_pada FROM produk p WHERE `+
			strings.Join(where, " AND ")+
			fmt.Sprintf(` ORDER BY lower(p.nama), p.id LIMIT $%d OFFSET $%d`, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, petakanError(err)
	}
	defer rows.Close()
	out := []Produk{}
	for rows.Next() {
		p, err := pindaiProduk(rows)
		if err != nil {
			return nil, petakanError(err)
		}
		out = append(out, *p)
	}
	if err := rows.Err(); err != nil {
		return nil, petakanError(err)
	}
	return out, nil
}

const kolomCabang = `p.id, p.barcode, p.nama, p.satuan, p.aktif, pc.stok, pc.stok_minimum, pc.stok < pc.stok_minimum, p.harga_jual, pc.harga_jual, COALESCE(pc.harga_jual, p.harga_jual)`

func pindaiCabang(row pemindai) (*ProdukCabang, error) {
	var (
		pc    ProdukCabang
		harga sql.NullInt64
	)
	if err := row.Scan(&pc.ProdukID, &pc.Barcode, &pc.Nama, &pc.Satuan, &pc.Aktif, &pc.Stok, &pc.StokMinimum, &pc.StokRendah,
		&pc.HargaJualMaster, &harga, &pc.HargaJualEfektif); err != nil {
		return nil, err
	}
	if harga.Valid {
		pc.HargaJualCabang = &harga.Int64
	}
	return &pc, nil
}

func (s StoreSQL) DaftarCabang(ctx context.Context, cabangID int64, f Filter) ([]ProdukCabang, error) {
	where, args := kondisi(f, []string{"pc.cabang_id = $1"}, []any{cabangID})
	if f.StokRendah {
		where = append(where, "pc.stok < pc.stok_minimum")
	}
	args = append(args, f.Limit, f.Offset)
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+kolomCabang+` FROM produk_cabang pc JOIN produk p ON p.id = pc.produk_id WHERE `+
			strings.Join(where, " AND ")+
			fmt.Sprintf(` ORDER BY lower(p.nama), p.id LIMIT $%d OFFSET $%d`, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, petakanError(err)
	}
	defer rows.Close()
	var out []ProdukCabang
	for rows.Next() {
		pc, err := pindaiCabang(rows)
		if err != nil {
			return nil, petakanError(err)
		}
		out = append(out, *pc)
	}
	if err := rows.Err(); err != nil {
		return nil, petakanError(err)
	}
	return out, nil
}

// AturCabang meng-upsert produk_cabang. Kolom stok sengaja tidak disentuh (saldo hanya berubah
// bersama mutasi_stok); baris baru mulai dari stok 0 sesuai default skema.
func (s StoreSQL) AturCabang(ctx context.Context, cabangID, produkID int64, p Pengaturan) (*ProdukCabang, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("produk: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op setelah Commit
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO produk_cabang (cabang_id, produk_id, stok_minimum, harga_jual) VALUES ($1, $2, $3, $4)
		 ON CONFLICT (cabang_id, produk_id) DO UPDATE SET stok_minimum = EXCLUDED.stok_minimum, harga_jual = EXCLUDED.harga_jual`,
		cabangID, produkID, p.StokMinimum, p.HargaJual); err != nil {
		return nil, petakanError(err)
	}
	pc, err := pindaiCabang(tx.QueryRowContext(ctx,
		`SELECT `+kolomCabang+` FROM produk_cabang pc JOIN produk p ON p.id = pc.produk_id WHERE pc.cabang_id = $1 AND pc.produk_id = $2`,
		cabangID, produkID))
	if err != nil {
		return nil, petakanError(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("produk: %w", err)
	}
	return pc, nil
}
