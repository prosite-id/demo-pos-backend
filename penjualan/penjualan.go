// Package penjualan menyediakan API transaksi penjualan kasir: satu permintaan membuat transaksi
// berstatus selesai, mengurangi stok cabang, dan mencatat mutasi stok.
//
// Hanya peran dengan IzinTransaksiJual (Kasir) yang boleh menjual, dan hanya di cabangnya sendiri
// serta selama punya shift terbuka. Harga selalu diambil server dari master/harga cabang: klien tidak
// bisa mengirim harga (Kasir tidak boleh mengubah harga manual). Harga beli (HPP) tidak pernah
// dikirim ke klien. Transaksi ditahan (hold), void/refund, dan promo ditangani task lain.
package penjualan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"app/auth"
)

// Batas masukan. maksQty * produk.maksHarga * maksItem tetap muat di BIGINT.
const (
	maksItem      = 100
	maksQty       = 10_000
	maksBayar     = 5
	maksNominal   = 1_000_000_000_000
	maksReferensi = 100
	maksBody      = 32 << 10
)

const (
	metodeTunai     = "tunai"
	ukuranStrukBawa = "80mm"
)

var (
	ErrShiftTutup       = errors.New("penjualan: tidak ada shift terbuka untuk kasir di cabang ini")
	ErrProdukTidakAda   = errors.New("penjualan: produk tidak tersedia di cabang ini")
	ErrStokKurang       = errors.New("penjualan: stok tidak cukup")
	ErrTotalNol         = errors.New("penjualan: total transaksi harus lebih dari nol")
	ErrBayarKurang      = errors.New("penjualan: pembayaran kurang dari total")
	ErrKembalianTunai   = errors.New("penjualan: kelebihan bayar hanya boleh dikembalikan dari uang tunai")
	wib                 = time.FixedZone("WIB", 7*60*60)
	metodeBayarDikenali = map[string]bool{"tunai": true, "qris": true, "transfer": true, "edc": true}
)

// ItemMasuk adalah satu baris belanja dari klien: produk dan jumlahnya.
type ItemMasuk struct {
	ProdukID int64
	Qty      int
}

// Bayar adalah satu pembayaran dari klien. Kembalian dihitung server.
type Bayar struct {
	Metode      string
	Nominal     int64
	NoReferensi string
}

// Penjualan adalah masukan Store.Jual yang sudah divalidasi bentuknya. Waktu menentukan dibayar_pada
// dan periode nomor transaksi (hari kalender WIB).
type Penjualan struct {
	CabangID    int64
	KasirID     int64
	Waktu       time.Time
	UkuranStruk string
	Item        []ItemMasuk
	Bayar       []Bayar
}

// ItemTransaksi adalah baris transaksi dengan harga yang dipakai saat itu.
type ItemTransaksi struct {
	ProdukID  int64  `json:"produk_id"`
	Barcode   string `json:"barcode"`
	Nama      string `json:"nama"`
	Qty       int    `json:"qty"`
	HargaJual int64  `json:"harga_jual"`
	Diskon    int64  `json:"diskon"`
	Subtotal  int64  `json:"subtotal"`
}

// PembayaranTransaksi adalah pembayaran yang tersimpan; Kembalian hanya terisi pada baris tunai.
type PembayaranTransaksi struct {
	Metode      string `json:"metode"`
	Nominal     int64  `json:"nominal"`
	Kembalian   int64  `json:"kembalian"`
	NoReferensi string `json:"no_referensi,omitempty"`
}

// Transaksi adalah hasil penjualan. Tidak memuat harga beli.
type Transaksi struct {
	ID          int64                 `json:"id"`
	Nomor       string                `json:"nomor"`
	CabangID    int64                 `json:"cabang_id"`
	ShiftID     int64                 `json:"shift_id"`
	KasirID     int64                 `json:"kasir_id"`
	Status      string                `json:"status"`
	Subtotal    int64                 `json:"subtotal"`
	Diskon      int64                 `json:"diskon"`
	Total       int64                 `json:"total"`
	Kembalian   int64                 `json:"kembalian"`
	UkuranStruk string                `json:"ukuran_struk"`
	DibayarPada time.Time             `json:"dibayar_pada"`
	Item        []ItemTransaksi       `json:"item"`
	Pembayaran  []PembayaranTransaksi `json:"pembayaran"`
}

// Store menyimpan penjualan secara atomik: transaksi, item, pembayaran, pengurangan stok, dan mutasi
// stok berhasil semua atau tidak sama sekali. Error domain: ErrShiftTutup, ErrProdukTidakAda,
// ErrStokKurang, ErrTotalNol, ErrBayarKurang, ErrKembalianTunai.
type Store interface {
	Jual(ctx context.Context, j Penjualan) (*Transaksi, error)
}

type handler struct {
	s   Store
	now func() time.Time
}

// Daftarkan memasang POST /api/cabang/{id}/transaksi (wajib IzinTransaksiJual dan cabang sendiri).
func Daftarkan(mux *http.ServeMux, l *auth.Layanan, s Store) {
	h := &handler{s: s, now: time.Now}
	mux.Handle("POST /api/cabang/{id}/transaksi", l.WajibCabang(auth.IzinTransaksiJual, auth.CabangPath("id"), http.HandlerFunc(h.jual)))
}

func tulisJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func tulisError(w http.ResponseWriter, status int, pesan string) {
	tulisJSON(w, status, map[string]string{"error": pesan})
}

// tulisErrorStore memetakan error Store ke status HTTP; error tak dikenal tidak dibocorkan ke klien.
func tulisErrorStore(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrShiftTutup):
		tulisError(w, http.StatusConflict, "buka shift terlebih dahulu sebelum menjual")
	case errors.Is(err, ErrProdukTidakAda):
		tulisError(w, http.StatusUnprocessableEntity, "ada produk yang tidak tersedia di cabang ini")
	case errors.Is(err, ErrStokKurang):
		tulisError(w, http.StatusConflict, "stok tidak cukup untuk salah satu produk")
	case errors.Is(err, ErrTotalNol):
		tulisError(w, http.StatusUnprocessableEntity, "total transaksi harus lebih dari nol")
	case errors.Is(err, ErrBayarKurang):
		tulisError(w, http.StatusUnprocessableEntity, "pembayaran kurang dari total transaksi")
	case errors.Is(err, ErrKembalianTunai):
		tulisError(w, http.StatusUnprocessableEntity, "kelebihan bayar hanya boleh dikembalikan dari uang tunai")
	default:
		tulisError(w, http.StatusInternalServerError, "terjadi kesalahan server")
	}
}

type reqItem struct {
	ProdukID int64 `json:"produk_id"`
	Qty      int64 `json:"qty"`
}

type reqBayar struct {
	Metode      string `json:"metode"`
	Nominal     int64  `json:"nominal"`
	NoReferensi string `json:"no_referensi"`
}

type reqJual struct {
	Item        []reqItem  `json:"item"`
	Pembayaran  []reqBayar `json:"pembayaran"`
	UkuranStruk string     `json:"ukuran_struk"`
}

// baca mendekode body JSON ketat (satu objek, tanpa field tak dikenal, maks 32 KB).
func baca(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maksBody)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil || d.More() {
		tulisError(w, http.StatusBadRequest, "body JSON tidak valid")
		return false
	}
	return true
}

// validasi memeriksa bentuk masukan dan mengembalikan pesan galat (kosong bila valid).
func validasi(req reqJual) ([]ItemMasuk, []Bayar, string, string) {
	if n := len(req.Item); n < 1 || n > maksItem {
		return nil, nil, "", "item wajib diisi, maksimal " + strconv.Itoa(maksItem) + " baris"
	}
	item := make([]ItemMasuk, len(req.Item))
	ada := make(map[int64]bool, len(req.Item))
	for i, it := range req.Item {
		switch {
		case it.ProdukID <= 0:
			return nil, nil, "", "produk_id tidak valid"
		case it.Qty < 1 || it.Qty > maksQty:
			return nil, nil, "", "qty harus antara 1 dan " + strconv.Itoa(maksQty)
		case ada[it.ProdukID]:
			return nil, nil, "", "produk yang sama tidak boleh muncul dua kali; gabungkan qty-nya"
		}
		ada[it.ProdukID] = true
		item[i] = ItemMasuk{ProdukID: it.ProdukID, Qty: int(it.Qty)}
	}
	if n := len(req.Pembayaran); n < 1 || n > maksBayar {
		return nil, nil, "", "pembayaran wajib diisi, maksimal " + strconv.Itoa(maksBayar) + " baris"
	}
	bayar := make([]Bayar, len(req.Pembayaran))
	for i, p := range req.Pembayaran {
		ref := strings.TrimSpace(p.NoReferensi)
		switch {
		case !metodeBayarDikenali[p.Metode]:
			return nil, nil, "", "metode harus tunai, qris, transfer, atau edc"
		case p.Nominal < 1 || p.Nominal > maksNominal:
			return nil, nil, "", "nominal pembayaran tidak valid"
		case utf8.RuneCountInString(ref) > maksReferensi || strings.IndexFunc(ref, unicode.IsControl) >= 0:
			return nil, nil, "", "no_referensi maksimal " + strconv.Itoa(maksReferensi) + " karakter tanpa karakter kontrol"
		case p.Metode == "edc" && ref == "":
			return nil, nil, "", "no_referensi wajib untuk pembayaran edc"
		}
		bayar[i] = Bayar{Metode: p.Metode, Nominal: p.Nominal, NoReferensi: ref}
	}
	ukuran := req.UkuranStruk
	if ukuran == "" {
		ukuran = ukuranStrukBawa
	}
	if ukuran != "58mm" && ukuran != "80mm" {
		return nil, nil, "", "ukuran_struk harus 58mm atau 80mm"
	}
	return item, bayar, ukuran, ""
}

func (h *handler) jual(w http.ResponseWriter, r *http.Request) {
	cabangID, _ := auth.CabangPath("id")(r) // sudah divalidasi WajibCabang
	var req reqJual
	if !baca(w, r, &req) {
		return
	}
	item, bayar, ukuran, pesan := validasi(req)
	if pesan != "" {
		tulisError(w, http.StatusBadRequest, pesan)
		return
	}
	t, err := h.s.Jual(r.Context(), Penjualan{
		CabangID: cabangID, KasirID: auth.PenggunaDari(r.Context()).ID, Waktu: h.now(),
		UkuranStruk: ukuran, Item: item, Bayar: bayar,
	})
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	tulisJSON(w, http.StatusCreated, t)
}

// ---------------------------------------------------------------- aturan bisnis (murni)

// BarisStok adalah produk di satu cabang beserta saldo dan harga yang berlaku (dibaca dengan kunci baris).
type BarisStok struct {
	ProdukID  int64
	Barcode   string
	Nama      string
	Aktif     bool
	Stok      int
	HargaJual int64 // harga efektif cabang
	HargaBeli int64
}

// SusunItem menghasilkan baris transaksi dari masukan dan baris stok: produk harus aktif dan stok cukup.
func SusunItem(m ItemMasuk, b BarisStok) (ItemTransaksi, error) {
	switch {
	case !b.Aktif:
		return ItemTransaksi{}, ErrProdukTidakAda
	case b.Stok < m.Qty:
		return ItemTransaksi{}, ErrStokKurang
	}
	return ItemTransaksi{ProdukID: b.ProdukID, Barcode: b.Barcode, Nama: b.Nama, Qty: m.Qty,
		HargaJual: b.HargaJual, Subtotal: int64(m.Qty) * b.HargaJual}, nil
}

// AlokasiBayar memastikan jumlah pembayaran menutup total dan membagi kembalian ke baris tunai.
// Kelebihan bayar hanya sah bila seluruhnya bisa dikembalikan dari uang tunai.
func AlokasiBayar(total int64, bayar []Bayar) ([]PembayaranTransaksi, error) {
	if total <= 0 {
		return nil, ErrTotalNol
	}
	var jumlah int64
	for _, b := range bayar {
		jumlah += b.Nominal
	}
	if jumlah < total {
		return nil, ErrBayarKurang
	}
	sisa := jumlah - total
	out := make([]PembayaranTransaksi, len(bayar))
	for i, b := range bayar {
		out[i] = PembayaranTransaksi{Metode: b.Metode, Nominal: b.Nominal, NoReferensi: b.NoReferensi}
		if b.Metode == metodeTunai && sisa > 0 {
			out[i].Kembalian = min(sisa, b.Nominal)
			sisa -= out[i].Kembalian
		}
	}
	if sisa > 0 {
		return nil, ErrKembalianTunai
	}
	return out, nil
}

// NomorTransaksi memformat TRX-{kode cabang}-{YYMMDD}-{urut} (lihat migrasi/0001, butir 7).
func NomorTransaksi(kode string, waktu time.Time, urut int) string {
	return fmt.Sprintf("TRX-%s-%s-%04d", kode, Periode(waktu), urut)
}

// Periode adalah YYMMDD menurut hari kalender WIB, dipakai untuk urutan_dokumen.periode.
func Periode(waktu time.Time) string {
	return waktu.In(wib).Format("060102")
}
