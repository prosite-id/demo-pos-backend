package laporan

import (
	"context"
	"database/sql"
	"fmt"
)

// StoreSQL mengimplementasikan Store di atas tabel cabang, transaksi, dan transaksi_item (migrasi/0001).
type StoreSQL struct{ DB *sql.DB }

// Ringkas menjumlahkan transaksi 'selesai' dengan dibayar_pada dalam [Mulai, Akhir). HPP dihitung per
// transaksi lebih dulu (subkueri) agar omzet tidak berlipat ganda oleh join ke item. Semua cabang
// (atau satu cabang yang diminta) muncul, termasuk yang tanpa transaksi.
func (s StoreSQL) Ringkas(ctx context.Context, k Kueri) ([]BarisCabang, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT c.id, c.kode, c.nama,
		        COUNT(x.id)::bigint,
		        COALESCE(SUM(x.total), 0)::bigint,
		        COALESCE(SUM(x.hpp), 0)::bigint
		 FROM cabang c
		 LEFT JOIN (
		     SELECT t.id, t.cabang_id, t.total,
		            (SELECT COALESCE(SUM(i.qty * i.harga_beli), 0) FROM transaksi_item i WHERE i.transaksi_id = t.id) AS hpp
		     FROM transaksi t
		     WHERE t.status = 'selesai' AND t.dibayar_pada >= $1 AND t.dibayar_pada < $2
		 ) x ON x.cabang_id = c.id
		 WHERE ($3::bigint IS NULL OR c.id = $3)
		 GROUP BY c.id, c.kode, c.nama
		 ORDER BY c.id`, k.Mulai, k.Akhir, k.CabangID)
	if err != nil {
		return nil, fmt.Errorf("laporan: %w", err)
	}
	defer rows.Close()
	var out []BarisCabang
	for rows.Next() {
		var b BarisCabang
		if err := rows.Scan(&b.CabangID, &b.Kode, &b.Nama, &b.JumlahTransaksi, &b.Omzet, &b.HPP); err != nil {
			return nil, fmt.Errorf("laporan: %w", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("laporan: %w", err)
	}
	if k.CabangID != nil && len(out) == 0 {
		return nil, ErrCabangTidakAda
	}
	return out, nil
}
