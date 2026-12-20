package pembelian

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
)

// StoreSQL mengimplementasikan Store di atas tabel supplier, purchase_order, po_item,
// penerimaan_barang, penerimaan_item, produk, produk_cabang, mutasi_stok, dan urutan_dokumen (migrasi/0001).
type StoreSQL struct{ DB *sql.DB }

func galat(err error) error { return fmt.Errorf("pembelian: %w", err) }

// ---------------------------------------------------------------- supplier

func (s StoreSQL) BuatSupplier(ctx context.Context, d DataSupplier) (*Supplier, error) {
	out := &Supplier{Nama: d.Nama, Telepon: d.Telepon, Alamat: d.Alamat, Aktif: true}
	if err := s.DB.QueryRowContext(ctx,
		`INSERT INTO supplier (nama, telepon, alamat) VALUES ($1, NULLIF($2, ''), NULLIF($3, '')) RETURNING id`,
		d.Nama, d.Telepon, d.Alamat).Scan(&out.ID); err != nil {
		return nil, galat(err)
	}
	return out, nil
}

func (s StoreSQL) UbahSupplier(ctx context.Context, id int64, d DataSupplier) (*Supplier, error) {
	out := &Supplier{ID: id, Nama: d.Nama, Telepon: d.Telepon, Alamat: d.Alamat, Aktif: d.Aktif}
	err := s.DB.QueryRowContext(ctx,
		`UPDATE supplier SET nama = $2, telepon = NULLIF($3, ''), alamat = NULLIF($4, ''), aktif = $5 WHERE id = $1 RETURNING id`,
		id, d.Nama, d.Telepon, d.Alamat, d.Aktif).Scan(&out.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSupplierTidakAda
	} else if err != nil {
		return nil, galat(err)
	}
	return out, nil
}

func (s StoreSQL) DaftarSupplier(ctx context.Context, semua bool) ([]Supplier, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, nama, COALESCE(telepon, ''), COALESCE(alamat, ''), aktif FROM supplier
		 WHERE $1 OR aktif ORDER BY lower(nama), id`, semua)
	if err != nil {
		return nil, galat(err)
	}
	defer rows.Close()
	var out []Supplier
	for rows.Next() {
		var x Supplier
		if err := rows.Scan(&x.ID, &x.Nama, &x.Telepon, &x.Alamat, &x.Aktif); err != nil {
			return nil, galat(err)
		}
		out = append(out, x)
	}
	if err := rows.Err(); err != nil {
		return nil, galat(err)
	}
	return out, nil
}

// ---------------------------------------------------------------- PO

// BuatPO memeriksa supplier dan produk (aktif), lalu menyimpan PO bersama item dan totalnya. Penghitung
// nomor dikunci paling akhir agar masa kunci pendek.
func (s StoreSQL) BuatPO(ctx context.Context, p Pesanan) (*PO, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, galat(err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op setelah Commit

	po := &PO{CabangID: p.CabangID, SupplierID: p.SupplierID, Tanggal: TanggalPO(p.Waktu), Status: StatusMenunggu,
		Total: TotalPO(p.Item), DibuatOleh: p.PembuatID, DibuatPada: p.Waktu.UTC()}
	var aktif bool
	err = tx.QueryRowContext(ctx, `SELECT nama, aktif FROM supplier WHERE id = $1 FOR SHARE`, p.SupplierID).Scan(&po.SupplierNama, &aktif)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSupplierTidakAda
	} else if err != nil {
		return nil, galat(err)
	}
	if !aktif {
		return nil, ErrSupplierNonaktif
	}

	item := append([]ItemPesanan(nil), p.Item...)
	sort.Slice(item, func(a, b int) bool { return item[a].ProdukID < item[b].ProdukID })
	info := make(map[int64]ItemPO, len(item))
	for _, it := range item {
		var x ItemPO
		err := tx.QueryRowContext(ctx, `SELECT barcode, nama FROM produk WHERE id = $1 AND aktif FOR SHARE`, it.ProdukID).Scan(&x.Barcode, &x.Nama)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrProdukTidakAda
		} else if err != nil {
			return nil, galat(err)
		}
		info[it.ProdukID] = x
	}

	var kode string
	var urut int
	if err := tx.QueryRowContext(ctx, `SELECT kode FROM cabang WHERE id = $1`, p.CabangID).Scan(&kode); errors.Is(err, sql.ErrNoRows) {
		return nil, ErrCabangTidakAda
	} else if err != nil {
		return nil, galat(err)
	}
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO urutan_dokumen (cabang_id, jenis, periode, terakhir) VALUES ($1, 'po', $2, 1)
		 ON CONFLICT (cabang_id, jenis, periode) DO UPDATE SET terakhir = urutan_dokumen.terakhir + 1 RETURNING terakhir`,
		p.CabangID, PeriodePO(p.Waktu)).Scan(&urut); err != nil {
		return nil, galat(err)
	}
	po.Nomor = NomorPO(kode, p.Waktu, urut)

	if err := tx.QueryRowContext(ctx,
		`INSERT INTO purchase_order (cabang_id, nomor, supplier_id, tanggal, status, total, dibuat_oleh, dibuat_pada)
		 VALUES ($1, $2, $3, $4, 'menunggu', $5, $6, $7) RETURNING id`,
		p.CabangID, po.Nomor, p.SupplierID, po.Tanggal, po.Total, p.PembuatID, p.Waktu).Scan(&po.ID); err != nil {
		return nil, galat(err)
	}
	for _, it := range p.Item { // urutan permintaan dipertahankan di respons
		x := info[it.ProdukID]
		x.ProdukID, x.Qty, x.HargaBeli, x.Subtotal = it.ProdukID, it.Qty, it.HargaBeli, int64(it.Qty)*it.HargaBeli
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO po_item (po_id, produk_id, qty, harga_beli) VALUES ($1, $2, $3, $4) RETURNING id`,
			po.ID, it.ProdukID, it.Qty, it.HargaBeli).Scan(&x.ID); err != nil {
			return nil, galat(err)
		}
		po.Item = append(po.Item, x)
	}
	if err := tx.Commit(); err != nil {
		return nil, galat(err)
	}
	return po, nil
}

const kolomPO = `po.id, po.nomor, po.cabang_id, po.supplier_id, s.nama, to_char(po.tanggal, 'YYYY-MM-DD'), po.status, po.total, po.dibuat_oleh, po.dibuat_pada`

func pindaiPO(sc interface{ Scan(...any) error }, po *PO) error {
	if err := sc.Scan(&po.ID, &po.Nomor, &po.CabangID, &po.SupplierID, &po.SupplierNama, &po.Tanggal, &po.Status, &po.Total, &po.DibuatOleh, &po.DibuatPada); err != nil {
		return err
	}
	po.DibuatPada = po.DibuatPada.UTC()
	return nil
}

func (s StoreSQL) AmbilPO(ctx context.Context, cabangID, poID int64) (*PO, error) {
	return ambilPO(ctx, s.DB, cabangID, poID)
}

type penanya interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func ambilPO(ctx context.Context, q penanya, cabangID, poID int64) (*PO, error) {
	po := &PO{}
	err := pindaiPO(q.QueryRowContext(ctx,
		`SELECT `+kolomPO+` FROM purchase_order po JOIN supplier s ON s.id = po.supplier_id WHERE po.id = $1 AND po.cabang_id = $2`,
		poID, cabangID), po)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrPOTidakAda
	} else if err != nil {
		return nil, galat(err)
	}
	rows, err := q.QueryContext(ctx,
		`SELECT i.id, i.produk_id, p.barcode, p.nama, i.qty, i.harga_beli, i.qty_diterima
		 FROM po_item i JOIN produk p ON p.id = i.produk_id WHERE i.po_id = $1 ORDER BY i.id`, poID)
	if err != nil {
		return nil, galat(err)
	}
	defer rows.Close()
	for rows.Next() {
		var x ItemPO
		if err := rows.Scan(&x.ID, &x.ProdukID, &x.Barcode, &x.Nama, &x.Qty, &x.HargaBeli, &x.QtyDiterima); err != nil {
			return nil, galat(err)
		}
		x.Subtotal = int64(x.Qty) * x.HargaBeli
		po.Item = append(po.Item, x)
	}
	if err := rows.Err(); err != nil {
		return nil, galat(err)
	}
	return po, nil
}

func (s StoreSQL) DaftarPO(ctx context.Context, cabangID int64, status string) ([]PO, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+kolomPO+` FROM purchase_order po JOIN supplier s ON s.id = po.supplier_id
		 WHERE po.cabang_id = $1 AND ($2::text = '' OR po.status = $2) ORDER BY po.id DESC LIMIT $3`,
		cabangID, status, maksDaftar)
	if err != nil {
		return nil, galat(err)
	}
	defer rows.Close()
	var out []PO
	for rows.Next() {
		var po PO
		if err := pindaiPO(rows, &po); err != nil {
			return nil, galat(err)
		}
		out = append(out, po)
	}
	if err := rows.Err(); err != nil {
		return nil, galat(err)
	}
	return out, nil
}

// BatalkanPO mengunci baris PO lalu membatalkannya bila masih menunggu (belum ada penerimaan).
func (s StoreSQL) BatalkanPO(ctx context.Context, cabangID, poID int64) (*PO, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, galat(err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op setelah Commit

	var status string
	err = tx.QueryRowContext(ctx, `SELECT status FROM purchase_order WHERE id = $1 AND cabang_id = $2 FOR UPDATE`, poID, cabangID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrPOTidakAda
	} else if err != nil {
		return nil, galat(err)
	}
	if err := PeriksaBatal(status); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE purchase_order SET status = 'batal' WHERE id = $1`, poID); err != nil {
		return nil, galat(err)
	}
	po, err := ambilPO(ctx, tx, cabangID, poID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, galat(err)
	}
	return po, nil
}

// ---------------------------------------------------------------- penerimaan

// Terima menjalankan seluruh penerimaan dalam satu transaksi DB. Urutan kunci: baris PO, baris
// produk_cabang berurutan menurut produk_id (sama dengan penjualan.Jual agar tidak saling deadlock),
// lalu baris produk (harga beli) berurutan menurut produk_id. Dua penerimaan serentak untuk PO yang sama
// tidak bisa melebihi qty PO karena sisa dihitung setelah baris PO terkunci.
func (s StoreSQL) Terima(ctx context.Context, p Penerimaan) (*HasilPenerimaan, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, galat(err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op setelah Commit

	var nomor, status string
	err = tx.QueryRowContext(ctx,
		`SELECT nomor, status FROM purchase_order WHERE id = $1 AND cabang_id = $2 FOR UPDATE`, p.POID, p.CabangID).Scan(&nomor, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrPOTidakAda
	} else if err != nil {
		return nil, galat(err)
	}

	rows, err := tx.QueryContext(ctx, `SELECT id, produk_id, qty, qty_diterima, harga_beli FROM po_item WHERE po_id = $1 ORDER BY produk_id`, p.POID)
	if err != nil {
		return nil, galat(err)
	}
	var baris []BarisPO
	for rows.Next() {
		var b BarisPO
		if err := rows.Scan(&b.ID, &b.ProdukID, &b.Qty, &b.QtyDiterima, &b.HargaBeli); err != nil {
			rows.Close()
			return nil, galat(err)
		}
		baris = append(baris, b)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, galat(err)
	}
	rows.Close()

	item, statusBaru, err := SusunPenerimaan(status, baris, p.Item)
	if err != nil {
		return nil, err
	}
	sort.Slice(item, func(a, b int) bool { return item[a].ProdukID < item[b].ProdukID })

	// Cabang baru/produk lama mungkin belum punya baris stok; saldo 0 tidak butuh mutasi.
	for _, it := range item {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO produk_cabang (cabang_id, produk_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, p.CabangID, it.ProdukID); err != nil {
			return nil, galat(err)
		}
	}
	for _, it := range item {
		if _, err := tx.ExecContext(ctx,
			`SELECT 1 FROM produk_cabang WHERE cabang_id = $1 AND produk_id = $2 FOR UPDATE`, p.CabangID, it.ProdukID); err != nil {
			return nil, galat(err)
		}
	}

	out := &HasilPenerimaan{POID: p.POID, NomorPO: nomor, StatusPO: statusBaru, DiterimaOleh: p.PenerimaID,
		DiterimaPada: p.Waktu.UTC(), Catatan: p.Catatan, Item: item}
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO penerimaan_barang (po_id, cabang_id, diterima_oleh, diterima_pada, catatan) VALUES ($1, $2, $3, $4, NULLIF($5, '')) RETURNING id`,
		p.POID, p.CabangID, p.PenerimaID, p.Waktu, p.Catatan).Scan(&out.ID); err != nil {
		return nil, galat(err)
	}
	for i, it := range out.Item {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO penerimaan_item (penerimaan_id, po_id, po_item_id, produk_id, qty, harga_beli) VALUES ($1, $2, $3, $4, $5, $6)`,
			out.ID, p.POID, it.POItemID, it.ProdukID, it.Qty, it.HargaBeli); err != nil {
			return nil, galat(err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE po_item SET qty_diterima = qty_diterima + $2 WHERE id = $1`, it.POItemID, it.Qty); err != nil {
			return nil, galat(err)
		}
		if err := tx.QueryRowContext(ctx,
			`UPDATE produk_cabang SET stok = stok + $3 WHERE cabang_id = $1 AND produk_id = $2 RETURNING stok`,
			p.CabangID, it.ProdukID, it.Qty).Scan(&out.Item[i].StokSetelah); err != nil {
			return nil, galat(err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO mutasi_stok (cabang_id, produk_id, jenis, qty, stok_setelah, penerimaan_id, catatan, dibuat_oleh, dibuat_pada)
			 VALUES ($1, $2, 'penerimaan_po', $3, $4, $5, $6, $7, $8)`,
			p.CabangID, it.ProdukID, it.Qty, out.Item[i].StokSetelah, out.ID, nomor, p.PenerimaID, p.Waktu); err != nil {
			return nil, galat(err)
		}
		// Harga beli terakhir produk (dasar HPP penjualan berikutnya); transaksi lama menyimpan snapshot.
		if _, err := tx.ExecContext(ctx,
			`UPDATE produk SET harga_beli = $2, diubah_pada = $3 WHERE id = $1`, it.ProdukID, it.HargaBeli, p.Waktu); err != nil {
			return nil, galat(err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE purchase_order SET status = $2 WHERE id = $1`, p.POID, statusBaru); err != nil {
		return nil, galat(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, galat(err)
	}
	return out, nil
}
