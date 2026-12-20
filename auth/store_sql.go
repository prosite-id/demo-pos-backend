package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// StoreSQL membaca tabel pengguna (skema migrasi/0001) lewat database/sql; placeholder gaya
// PostgreSQL ($1). Driver didaftarkan oleh pemanggil (lihat main.go).
type StoreSQL struct{ DB *sql.DB }

const pilihPengguna = `SELECT id, nama_pengguna, nama_lengkap, kata_sandi_hash, COALESCE(pin_hash, ''), peran, cabang_id, aktif FROM pengguna WHERE `

func (s StoreSQL) PenggunaByNama(ctx context.Context, nama string) (*Pengguna, error) {
	return s.cari(ctx, pilihPengguna+`nama_pengguna = $1`, nama)
}

func (s StoreSQL) PenggunaByID(ctx context.Context, id int64) (*Pengguna, error) {
	return s.cari(ctx, pilihPengguna+`id = $1`, id)
}

func (s StoreSQL) cari(ctx context.Context, query string, arg any) (*Pengguna, error) {
	var (
		u      Pengguna
		peran  string
		cabang sql.NullInt64
	)
	err := s.DB.QueryRowContext(ctx, query, arg).Scan(&u.ID, &u.NamaPengguna, &u.NamaLengkap, &u.KataSandiHash, &u.PinHash, &peran, &cabang, &u.Aktif)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTidakDitemukan
	}
	if err != nil {
		return nil, fmt.Errorf("membaca pengguna: %w", err)
	}
	u.Peran = Peran(peran)
	if cabang.Valid {
		u.CabangID = &cabang.Int64
	}
	return &u, nil
}
