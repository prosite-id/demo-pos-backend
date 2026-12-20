package pembatalan

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

const maksDaftar = 100

// StoreSQL mengimplementasikan Store di atas tabel permintaan_pembatalan, transaksi, transaksi_item,
// produk_cabang, dan mutasi_stok (migrasi/0001).
type StoreSQL struct{ DB *sql.DB }

func galat(err error) error { return fmt.Errorf("pembatalan: %w", err) }

// Ajukan mengunci baris transaksi (FOR UPDATE) lalu memeriksa status dan permintaan yang menunggu,
// sehingga dua pengajuan serentak untuk transaksi yang sama tidak lolos bersamaan.
func (s StoreSQL) Ajukan(ctx context.Context, p Pengajuan) (*Permintaan, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, galat(err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op setelah Commit

	var status, nomor string
	var total int64
	err = tx.QueryRowContext(ctx,
		`SELECT status, COALESCE(nomor, ''), total FROM transaksi WHERE id = $1 AND cabang_id = $2 FOR UPDATE`,
		p.TransaksiID, p.CabangID).Scan(&status, &nomor, &total)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTransaksiTidakAda
	} else if err != nil {
		return nil, galat(err)
	}
	var ada bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM permintaan_pembatalan WHERE transaksi_id = $1 AND status = 'menunggu')`,
		p.TransaksiID).Scan(&ada); err != nil {
		return nil, galat(err)
	}
	if err := PeriksaPengajuan(status, ada); err != nil {
		return nil, err
	}

	out := &Permintaan{TransaksiID: p.TransaksiID, NomorTransaksi: nomor, Jenis: p.Jenis, Nominal: total,
		Alasan: p.Alasan, Status: StatusMenunggu, DimintaOleh: p.PemintaID, DimintaPada: p.Waktu.UTC()}
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO permintaan_pembatalan (transaksi_id, jenis, nominal, alasan, status, diminta_oleh, diminta_pada)
		 VALUES ($1, $2, $3, $4, 'menunggu', $5, $6) RETURNING id`,
		p.TransaksiID, p.Jenis, total, p.Alasan, p.PemintaID, p.Waktu).Scan(&out.ID); err != nil {
		return nil, galat(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, galat(err)
	}
	return out, nil
}

// Putuskan menjalankan keputusan dalam satu transaksi DB. Urutan kunci: baris transaksi, baris
// permintaan, lalu produk_cabang berurutan menurut produk_id (sama dengan penjualan.Jual agar tidak
// saling deadlock). Persetujuan mengubah status transaksi, mengembalikan stok bersama satu baris
// mutasi_stok per produk (migrasi/0001, no. 1), dan mencatat penyetuju.
func (s StoreSQL) Putuskan(ctx context.Context, p Putusan) (*Permintaan, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, galat(err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op setelah Commit

	// transaksi_id tidak pernah berubah, jadi aman dibaca tanpa kunci untuk menentukan urutan kunci.
	var tid int64
	err = tx.QueryRowContext(ctx,
		`SELECT pb.transaksi_id FROM permintaan_pembatalan pb JOIN transaksi t ON t.id = pb.transaksi_id
		 WHERE pb.id = $1 AND t.cabang_id = $2`, p.PermintaanID, p.CabangID).Scan(&tid)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrPermintaanTidakAda
	} else if err != nil {
		return nil, galat(err)
	}
	var statusTrx, nomor string
	if err := tx.QueryRowContext(ctx,
		`SELECT status, COALESCE(nomor, '') FROM transaksi WHERE id = $1 FOR UPDATE`, tid).Scan(&statusTrx, &nomor); err != nil {
		return nil, galat(err)
	}
	out := &Permintaan{ID: p.PermintaanID, TransaksiID: tid, NomorTransaksi: nomor}
	if err := tx.QueryRowContext(ctx,
		`SELECT jenis, nominal, alasan, status, diminta_oleh, diminta_pada FROM permintaan_pembatalan WHERE id = $1 FOR UPDATE`,
		p.PermintaanID).Scan(&out.Jenis, &out.Nominal, &out.Alasan, &out.Status, &out.DimintaOleh, &out.DimintaPada); err != nil {
		return nil, galat(err)
	}
	out.DimintaPada = out.DimintaPada.UTC()
	if err := PeriksaPutusan(out.Status, out.DimintaOleh, p.PenyetujuID, p.Setujui, statusTrx); err != nil {
		return nil, err
	}

	out.Status = StatusDitolak
	if p.Setujui {
		out.Status = StatusDisetujui
		if out.Penyesuaian, err = s.kembalikan(ctx, tx, p, out); err != nil {
			return nil, err
		}
	}
	waktu := p.Waktu.UTC()
	out.DiputuskanOleh, out.DiputuskanPada, out.CatatanKeputusan = &p.PenyetujuID, &waktu, p.Catatan
	if _, err := tx.ExecContext(ctx,
		`UPDATE permintaan_pembatalan SET status = $2, diputuskan_oleh = $3, diputuskan_pada = $4, catatan_keputusan = NULLIF($5, '') WHERE id = $1`,
		p.PermintaanID, out.Status, p.PenyetujuID, p.Waktu, p.Catatan); err != nil {
		return nil, galat(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, galat(err)
	}
	return out, nil
}

// kembalikan mengubah status transaksi menjadi jenis permintaan (void/refund) dan mengembalikan stok.
func (StoreSQL) kembalikan(ctx context.Context, tx *sql.Tx, p Putusan, pb *Permintaan) (*Penyesuaian, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE transaksi SET status = $2 WHERE id = $1`, pb.TransaksiID, pb.Jenis); err != nil {
		return nil, galat(err)
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT produk_id, qty FROM transaksi_item WHERE transaksi_id = $1 ORDER BY produk_id`, pb.TransaksiID)
	if err != nil {
		return nil, galat(err)
	}
	var item []StokKembali
	for rows.Next() {
		var k StokKembali
		if err := rows.Scan(&k.ProdukID, &k.Qty); err != nil {
			rows.Close()
			return nil, galat(err)
		}
		item = append(item, k)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, galat(err)
	}
	rows.Close()

	for i, k := range item {
		if err := tx.QueryRowContext(ctx,
			`UPDATE produk_cabang SET stok = stok + $3 WHERE cabang_id = $1 AND produk_id = $2 RETURNING stok`,
			p.CabangID, k.ProdukID, k.Qty).Scan(&item[i].StokSetelah); err != nil {
			return nil, galat(err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO mutasi_stok (cabang_id, produk_id, jenis, qty, stok_setelah, transaksi_id, catatan, dibuat_oleh, dibuat_pada)
			 VALUES ($1, $2, 'pembatalan_penjualan', $3, $4, $5, $6, $7, $8)`,
			p.CabangID, k.ProdukID, k.Qty, item[i].StokSetelah, pb.TransaksiID, pb.Jenis, p.PenyetujuID, p.Waktu); err != nil {
			return nil, galat(err)
		}
	}
	return &Penyesuaian{StatusTransaksi: pb.Jenis, OmzetDikurangi: pb.Nominal, Stok: item}, nil
}

// Daftar mengembalikan permintaan cabang (terbaru dulu, maksimal 100) beserta penyetujunya.
func (s StoreSQL) Daftar(ctx context.Context, cabangID int64, status string) ([]Permintaan, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT pb.id, pb.transaksi_id, COALESCE(t.nomor, ''), pb.jenis, pb.nominal, pb.alasan, pb.status,
		        pb.diminta_oleh, pb.diminta_pada, pb.diputuskan_oleh, pb.diputuskan_pada, COALESCE(pb.catatan_keputusan, '')
		 FROM permintaan_pembatalan pb JOIN transaksi t ON t.id = pb.transaksi_id
		 WHERE t.cabang_id = $1 AND ($2::text = '' OR pb.status = $2)
		 ORDER BY pb.id DESC LIMIT $3`, cabangID, status, maksDaftar)
	if err != nil {
		return nil, galat(err)
	}
	defer rows.Close()
	var out []Permintaan
	for rows.Next() {
		var p Permintaan
		var oleh sql.NullInt64
		var pada sql.NullTime
		if err := rows.Scan(&p.ID, &p.TransaksiID, &p.NomorTransaksi, &p.Jenis, &p.Nominal, &p.Alasan, &p.Status,
			&p.DimintaOleh, &p.DimintaPada, &oleh, &pada, &p.CatatanKeputusan); err != nil {
			return nil, galat(err)
		}
		if oleh.Valid {
			p.DiputuskanOleh = &oleh.Int64
		}
		if pada.Valid {
			t := pada.Time.UTC()
			p.DiputuskanPada = &t
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, galat(err)
	}
	return out, nil
}
