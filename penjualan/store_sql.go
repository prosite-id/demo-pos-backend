package penjualan

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
)

// StoreSQL mengimplementasikan Store di atas tabel transaksi, transaksi_item, pembayaran,
// produk_cabang, mutasi_stok, shift, dan urutan_dokumen (migrasi/0001).
type StoreSQL struct{ DB *sql.DB }

func galat(err error) error { return fmt.Errorf("penjualan: %w", err) }

// Jual menjalankan seluruh penjualan dalam satu transaksi DB. Baris produk_cabang dikunci
// (FOR UPDATE) berurutan menurut produk_id agar penjualan serentak tidak saling deadlock dan stok
// tidak bisa terjual ganda; saldo berubah bersama satu baris mutasi_stok per produk (migrasi/0001, no. 1).
// Penghitung nomor dikunci paling akhir agar masa kunci pendek.
func (s StoreSQL) Jual(ctx context.Context, j Penjualan) (*Transaksi, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, galat(err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op setelah Commit

	var shiftID int64
	err = tx.QueryRowContext(ctx,
		`SELECT id FROM shift WHERE cabang_id = $1 AND kasir_id = $2 AND ditutup_pada IS NULL FOR SHARE`,
		j.CabangID, j.KasirID).Scan(&shiftID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrShiftTutup
	} else if err != nil {
		return nil, galat(err)
	}

	urutan := append([]ItemMasuk(nil), j.Item...)
	sort.Slice(urutan, func(a, b int) bool { return urutan[a].ProdukID < urutan[b].ProdukID })
	baris := make(map[int64]BarisStok, len(urutan))
	for _, m := range urutan {
		var b BarisStok
		err := tx.QueryRowContext(ctx,
			`SELECT p.id, p.barcode, p.nama, p.aktif, pc.stok, COALESCE(pc.harga_jual, p.harga_jual), p.harga_beli
			 FROM produk_cabang pc JOIN produk p ON p.id = pc.produk_id
			 WHERE pc.cabang_id = $1 AND pc.produk_id = $2 FOR UPDATE OF pc`,
			j.CabangID, m.ProdukID).Scan(&b.ProdukID, &b.Barcode, &b.Nama, &b.Aktif, &b.Stok, &b.HargaJual, &b.HargaBeli)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrProdukTidakAda
		} else if err != nil {
			return nil, galat(err)
		}
		baris[m.ProdukID] = b
	}

	// Susun item sesuai urutan permintaan (struk mengikuti urutan scan kasir).
	t := &Transaksi{CabangID: j.CabangID, ShiftID: shiftID, KasirID: j.KasirID, Status: "selesai", UkuranStruk: j.UkuranStruk, DibayarPada: j.Waktu.UTC()}
	for _, m := range j.Item {
		it, err := SusunItem(m, baris[m.ProdukID])
		if err != nil {
			return nil, err
		}
		t.Item = append(t.Item, it)
		t.Subtotal += it.Subtotal
	}
	t.Total = t.Subtotal
	if t.Pembayaran, err = AlokasiBayar(t.Total, j.Bayar); err != nil {
		return nil, err
	}
	for _, p := range t.Pembayaran {
		t.Kembalian += p.Kembalian
	}

	var kode string
	var urut int
	if err := tx.QueryRowContext(ctx, `SELECT kode FROM cabang WHERE id = $1`, j.CabangID).Scan(&kode); err != nil {
		return nil, galat(err)
	}
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO urutan_dokumen (cabang_id, jenis, periode, terakhir) VALUES ($1, 'transaksi', $2, 1)
		 ON CONFLICT (cabang_id, jenis, periode) DO UPDATE SET terakhir = urutan_dokumen.terakhir + 1 RETURNING terakhir`,
		j.CabangID, Periode(j.Waktu)).Scan(&urut); err != nil {
		return nil, galat(err)
	}
	t.Nomor = NomorTransaksi(kode, j.Waktu, urut)

	if err := tx.QueryRowContext(ctx,
		`INSERT INTO transaksi (cabang_id, nomor, shift_id, kasir_id, status, subtotal, diskon, total, ukuran_struk, dibuat_pada, dibayar_pada)
		 VALUES ($1, $2, $3, $4, 'selesai', $5, 0, $6, $7, $8, $8) RETURNING id`,
		j.CabangID, t.Nomor, shiftID, j.KasirID, t.Subtotal, t.Total, j.UkuranStruk, j.Waktu).Scan(&t.ID); err != nil {
		return nil, galat(err)
	}

	for _, it := range t.Item {
		b := baris[it.ProdukID]
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO transaksi_item (cabang_id, transaksi_id, produk_id, qty, harga_jual, harga_beli, diskon) VALUES ($1, $2, $3, $4, $5, $6, 0)`,
			j.CabangID, t.ID, it.ProdukID, it.Qty, it.HargaJual, b.HargaBeli); err != nil {
			return nil, galat(err)
		}
		var setelah int
		if err := tx.QueryRowContext(ctx,
			`UPDATE produk_cabang SET stok = stok - $3 WHERE cabang_id = $1 AND produk_id = $2 RETURNING stok`,
			j.CabangID, it.ProdukID, it.Qty).Scan(&setelah); err != nil {
			return nil, galat(err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO mutasi_stok (cabang_id, produk_id, jenis, qty, stok_setelah, transaksi_id, dibuat_oleh, dibuat_pada)
			 VALUES ($1, $2, 'penjualan', $3, $4, $5, $6, $7)`,
			j.CabangID, it.ProdukID, -it.Qty, setelah, t.ID, j.KasirID, j.Waktu); err != nil {
			return nil, galat(err)
		}
	}
	for _, p := range t.Pembayaran {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO pembayaran (transaksi_id, metode, nominal, kembalian, no_referensi, dibuat_pada) VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6)`,
			t.ID, p.Metode, p.Nominal, p.Kembalian, p.NoReferensi, j.Waktu); err != nil {
			return nil, galat(err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, galat(err)
	}
	return t, nil
}
