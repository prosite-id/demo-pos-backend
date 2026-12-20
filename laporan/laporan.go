// Package laporan menyediakan API laporan keuangan Owner: omzet, HPP, dan laba kotor per cabang dan periode.
//
// Definisi (selaras dengan migrasi/0001 pada tabel transaksi_item dan pembatalan.Penyesuaian):
//   - Omzet     = SUM(transaksi.total) transaksi berstatus 'selesai' (setelah diskon). Transaksi ditahan,
//     void, dan refund tidak dihitung, jadi pembatalan otomatis mengurangi omzet.
//   - HPP       = SUM(qty * harga_beli) item transaksi yang sama; harga_beli adalah snapshot saat transaksi,
//     sehingga laporan lama tidak berubah ketika harga beli produk diperbarui.
//   - Laba kotor = Omzet - HPP (bisa negatif).
//
// Transaksi dikelompokkan menurut tanggal dibayar (transaksi.dibayar_pada) dalam zona WIB (UTC+7) dengan
// batas periode inklusif: dari 00:00 WIB hari "dari" sampai 23:59:59 WIB hari "sampai".
// Laporan memuat harga beli (HPP), jadi hanya Owner yang berhak (IzinLaporanOmzet, IzinLaporanHPP,
// dan IzinLaporanLabaKotor sekaligus).
package laporan

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"app/auth"
)

const (
	formatTanggal = "2006-01-02"
	// MaksHariPeriode membatasi rentang satu permintaan agar kueri agregat tetap ringan.
	MaksHariPeriode = 366
)

// ZonaLaporan adalah zona waktu batas hari laporan (WIB, tanpa DST).
var ZonaLaporan = time.FixedZone("WIB", 7*60*60)

// ErrCabangTidakAda dikembalikan Store bila cabang yang diminta tidak ada.
var ErrCabangTidakAda = errors.New("laporan: cabang tidak ditemukan")

// Kueri adalah masukan Store.Ringkas. Mulai inklusif, Akhir eksklusif (keduanya instan absolut).
// CabangID nil berarti semua cabang.
type Kueri struct {
	Mulai, Akhir time.Time
	CabangID     *int64
}

// Angka adalah ukuran keuangan dalam rupiah.
type Angka struct {
	JumlahTransaksi int64 `json:"jumlah_transaksi"`
	Omzet           int64 `json:"omzet"`
	HPP             int64 `json:"hpp"`
	LabaKotor       int64 `json:"laba_kotor"`
}

// BarisCabang adalah ringkasan satu cabang. Cabang tanpa transaksi pada periode tetap muncul dengan nol.
type BarisCabang struct {
	CabangID int64  `json:"cabang_id"`
	Kode     string `json:"kode"`
	Nama     string `json:"nama"`
	Angka
}

// Laporan adalah isi respons.
type Laporan struct {
	Dari   string        `json:"dari"`
	Sampai string        `json:"sampai"`
	Zona   string        `json:"zona"`
	Cabang []BarisCabang `json:"cabang"`
	Total  Angka         `json:"total"`
}

// Store membaca agregat dari penyimpanan. Hasil diurutkan menurut cabang_id; Omzet, HPP, dan
// JumlahTransaksi sudah terisi (LabaKotor dihitung oleh pemanggil lewat LabaKotor/Jumlahkan).
// Error domain: ErrCabangTidakAda.
type Store interface {
	Ringkas(ctx context.Context, k Kueri) ([]BarisCabang, error)
}

type handler struct{ s Store }

// Daftarkan memasang:
//
//	GET /api/laporan/laba?dari=YYYY-MM-DD&sampai=YYYY-MM-DD[&cabang_id=N]  omzet, HPP, laba kotor (Owner)
func Daftarkan(mux *http.ServeMux, l *auth.Layanan, s Store) {
	h := &handler{s: s}
	mux.Handle("GET /api/laporan/laba", l.Wajib(auth.IzinLaporanOmzet, http.HandlerFunc(h.laba)))
}

func tulisJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func tulisError(w http.ResponseWriter, status int, pesan string) {
	tulisJSON(w, status, map[string]string{"error": pesan})
}

// LabaKotor menghitung omzet dikurangi HPP.
func LabaKotor(omzet, hpp int64) int64 { return omzet - hpp }

// Jumlahkan mengisi LabaKotor tiap baris dan mengembalikan total seluruh baris.
func Jumlahkan(baris []BarisCabang) Angka {
	var t Angka
	for i := range baris {
		baris[i].LabaKotor = LabaKotor(baris[i].Omzet, baris[i].HPP)
		t.JumlahTransaksi += baris[i].JumlahTransaksi
		t.Omzet += baris[i].Omzet
		t.HPP += baris[i].HPP
	}
	t.LabaKotor = LabaKotor(t.Omzet, t.HPP)
	return t
}

// Periode mengubah tanggal "dari" dan "sampai" (YYYY-MM-DD, inklusif) menjadi rentang [mulai, akhir)
// dalam ZonaLaporan. Galat berisi pesan yang aman ditampilkan ke klien.
func Periode(dari, sampai string) (mulai, akhir time.Time, err error) {
	d, err := time.ParseInLocation(formatTanggal, dari, ZonaLaporan)
	if err != nil {
		return mulai, akhir, errors.New("dari wajib berformat YYYY-MM-DD")
	}
	s, err := time.ParseInLocation(formatTanggal, sampai, ZonaLaporan)
	if err != nil {
		return mulai, akhir, errors.New("sampai wajib berformat YYYY-MM-DD")
	}
	if s.Before(d) {
		return mulai, akhir, errors.New("sampai tidak boleh sebelum dari")
	}
	akhir = s.AddDate(0, 0, 1)
	if akhir.Sub(d) > MaksHariPeriode*24*time.Hour {
		return mulai, akhir, errors.New("periode maksimal " + strconv.Itoa(MaksHariPeriode) + " hari")
	}
	return d.UTC(), akhir.UTC(), nil
}

func (h *handler) laba(w http.ResponseWriter, r *http.Request) {
	// Laporan ini memuat ketiganya; jangan bocorkan HPP ke peran yang hanya punya sebagian izin.
	u := auth.PenggunaDari(r.Context())
	if !u.Boleh(auth.IzinLaporanHPP) || !u.Boleh(auth.IzinLaporanLabaKotor) {
		tulisError(w, http.StatusForbidden, "peran Anda tidak berhak melakukan ini")
		return
	}
	q := r.URL.Query()
	mulai, akhir, err := Periode(q.Get("dari"), q.Get("sampai"))
	if err != nil {
		tulisError(w, http.StatusBadRequest, err.Error())
		return
	}
	k := Kueri{Mulai: mulai, Akhir: akhir}
	if v := q.Get("cabang_id"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			tulisError(w, http.StatusBadRequest, "cabang_id tidak valid")
			return
		}
		k.CabangID = &id
	}
	baris, err := h.s.Ringkas(r.Context(), k)
	switch {
	case errors.Is(err, ErrCabangTidakAda):
		tulisError(w, http.StatusNotFound, "cabang tidak ditemukan")
		return
	case err != nil:
		tulisError(w, http.StatusInternalServerError, "terjadi kesalahan server")
		return
	}
	if baris == nil {
		baris = []BarisCabang{}
	}
	total := Jumlahkan(baris)
	w.Header().Set("Cache-Control", "no-store")
	tulisJSON(w, http.StatusOK, Laporan{
		Dari: q.Get("dari"), Sampai: q.Get("sampai"), Zona: "Asia/Jakarta (UTC+7)", Cabang: baris, Total: total,
	})
}
