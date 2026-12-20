// Package pembelian menyediakan API pembelian dari supplier: master supplier, PO sederhana per cabang,
// dan penerimaan barang.
//
// Supplier dikelola Owner (IzinSupplierKelola). PO dibuat/dibatalkan/dilihat Kepala Toko atau Owner di
// cabang yang boleh diaksesnya (IzinPembelianKelola). Penerimaan barang adalah "stok masuk" sehingga
// memakai IzinStokMasuk (Kepala Toko). Kasir tidak punya akses apa pun ke sini: PO memuat harga beli (HPP).
//
// Penerimaan (parsial atau penuh) dalam satu transaksi DB: stok cabang bertambah bersama satu baris
// mutasi_stok 'penerimaan_po' per produk (migrasi/0001, no. 1), qty_diterima PO bertambah, status PO
// menjadi diterima_sebagian/diterima, dan produk.harga_beli diperbarui ke harga di PO (harga beli
// terakhir; penerimaan tidak bisa menimpanya, harga PO minimal Rp1). Transaksi penjualan lama tidak berubah karena menyimpan snapshot harga beli.
package pembelian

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

// Batas masukan. maksQty * maksHarga * maksItem tetap muat di BIGINT.
const (
	maksItem    = 100
	maksQty     = 100_000
	maksHarga   = 1_000_000_000
	maksNama    = 150
	maksTelepon = 30
	maksAlamat  = 500
	maksCatatan = 500
	maksBody    = 32 << 10
	maksDaftar  = 100
)

const (
	layoutPeriodePO = "0601"
	layoutTanggal   = "2006-01-02"
)

const (
	StatusMenunggu         = "menunggu"
	StatusDiterimaSebagian = "diterima_sebagian"
	StatusDiterima         = "diterima"
	StatusBatal            = "batal"
)

var (
	wib = time.FixedZone("WIB", 7*60*60)

	ErrCabangTidakAda   = errors.New("pembelian: cabang tidak ditemukan")
	ErrSupplierTidakAda = errors.New("pembelian: supplier tidak ditemukan")
	ErrSupplierNonaktif = errors.New("pembelian: supplier tidak aktif")
	ErrProdukTidakAda   = errors.New("pembelian: produk tidak ditemukan atau tidak aktif")
	ErrPOTidakAda       = errors.New("pembelian: PO tidak ditemukan di cabang ini")
	ErrPOSudahSelesai   = errors.New("pembelian: PO sudah diterima penuh atau dibatalkan")
	ErrPOTidakBisaBatal = errors.New("pembelian: hanya PO berstatus menunggu yang bisa dibatalkan")
	ErrItemBukanPO      = errors.New("pembelian: produk tidak ada di PO ini")
	ErrQtyMelebihiSisa  = errors.New("pembelian: qty melebihi sisa yang belum diterima")
	ErrDuplikatItem     = errors.New("pembelian: produk yang sama tidak boleh muncul dua kali")
	ErrPenerimaanKosong = errors.New("pembelian: penerimaan harus memuat minimal satu item")
)

// ---------------------------------------------------------------- tipe

// Supplier adalah master pemasok (berlaku untuk semua cabang).
type Supplier struct {
	ID      int64  `json:"id"`
	Nama    string `json:"nama"`
	Telepon string `json:"telepon"`
	Alamat  string `json:"alamat"`
	Aktif   bool   `json:"aktif"`
}

// DataSupplier adalah masukan buat/ubah supplier yang sudah divalidasi.
type DataSupplier struct {
	Nama    string
	Telepon string
	Alamat  string
	Aktif   bool
}

// ItemPesanan adalah satu baris PO dari klien.
type ItemPesanan struct {
	ProdukID  int64
	Qty       int
	HargaBeli int64
}

// Pesanan adalah masukan Store.BuatPO yang sudah divalidasi bentuknya. Waktu menentukan tanggal PO
// dan periode nomor (WIB).
type Pesanan struct {
	CabangID   int64
	SupplierID int64
	PembuatID  int64
	Waktu      time.Time
	Item       []ItemPesanan
}

// ItemPO adalah baris PO yang tersimpan.
type ItemPO struct {
	ID          int64  `json:"id"`
	ProdukID    int64  `json:"produk_id"`
	Barcode     string `json:"barcode"`
	Nama        string `json:"nama"`
	Qty         int    `json:"qty"`
	HargaBeli   int64  `json:"harga_beli"`
	QtyDiterima int    `json:"qty_diterima"`
	Subtotal    int64  `json:"subtotal"`
}

// PO adalah purchase order. Daftar PO tidak memuat Item.
type PO struct {
	ID           int64     `json:"id"`
	Nomor        string    `json:"nomor"`
	CabangID     int64     `json:"cabang_id"`
	SupplierID   int64     `json:"supplier_id"`
	SupplierNama string    `json:"supplier_nama"`
	Tanggal      string    `json:"tanggal"`
	Status       string    `json:"status"`
	Total        int64     `json:"total"`
	DibuatOleh   int64     `json:"dibuat_oleh"`
	DibuatPada   time.Time `json:"dibuat_pada"`
	Item         []ItemPO  `json:"item,omitempty"`
}

// ItemTerima adalah satu baris penerimaan dari klien. Harga beli tidak bisa dikirim: selalu harga di PO,
// sehingga penerimaan (Kepala Toko) tidak bisa menimpa harga beli global produk, yang aturan hak
// aksesnya sama dengan master harga (IzinHargaKelola, Owner).
type ItemTerima struct {
	ProdukID int64
	Qty      int
}

// Penerimaan adalah masukan Store.Terima yang sudah divalidasi bentuknya.
type Penerimaan struct {
	CabangID   int64
	POID       int64
	PenerimaID int64
	Waktu      time.Time
	Catatan    string
	Item       []ItemTerima
}

// ItemDiterima adalah baris penerimaan hasil susunan: POItemID dan harga beli sudah final.
type ItemDiterima struct {
	POItemID  int64 `json:"-"`
	ProdukID  int64 `json:"produk_id"`
	Qty       int   `json:"qty"`
	HargaBeli int64 `json:"harga_beli"`
	// StokSetelah adalah saldo stok cabang setelah penerimaan (diisi Store).
	StokSetelah int `json:"stok_setelah"`
}

// HasilPenerimaan adalah dampak penerimaan: stok bertambah, harga beli diperbarui, status PO baru.
type HasilPenerimaan struct {
	ID           int64          `json:"id"`
	POID         int64          `json:"po_id"`
	NomorPO      string         `json:"nomor_po"`
	StatusPO     string         `json:"status_po"`
	DiterimaOleh int64          `json:"diterima_oleh"`
	DiterimaPada time.Time      `json:"diterima_pada"`
	Catatan      string         `json:"catatan,omitempty"`
	Item         []ItemDiterima `json:"item"`
}

// Store menyimpan data pembelian. Penerimaan atomik: penerimaan, stok, mutasi, qty_diterima PO,
// status PO, dan harga beli produk berhasil semua atau tidak sama sekali. Error domain: lihat var Err*.
// DaftarPO mengurutkan dari yang terbaru (maksimal 100); status kosong berarti semua status.
type Store interface {
	BuatSupplier(ctx context.Context, d DataSupplier) (*Supplier, error)
	UbahSupplier(ctx context.Context, id int64, d DataSupplier) (*Supplier, error)
	DaftarSupplier(ctx context.Context, semua bool) ([]Supplier, error)

	BuatPO(ctx context.Context, p Pesanan) (*PO, error)
	AmbilPO(ctx context.Context, cabangID, poID int64) (*PO, error)
	DaftarPO(ctx context.Context, cabangID int64, status string) ([]PO, error)
	BatalkanPO(ctx context.Context, cabangID, poID int64) (*PO, error)

	Terima(ctx context.Context, p Penerimaan) (*HasilPenerimaan, error)
}

type handler struct {
	s   Store
	now func() time.Time
}

// Daftarkan memasang:
//
//	POST /api/supplier                              buat supplier (Owner)
//	GET  /api/supplier?aktif=semua                  daftar supplier (Kepala Toko/Owner), bawaan hanya yang aktif
//	PUT  /api/supplier/{id}                         ubah supplier (Owner)
//	POST /api/cabang/{id}/po                        buat PO (Kepala Toko/Owner, cabang yang boleh diakses)
//	GET  /api/cabang/{id}/po?status=                daftar PO
//	GET  /api/cabang/{id}/po/{pid}                  rincian PO
//	POST /api/cabang/{id}/po/{pid}/batal            batalkan PO yang masih menunggu
//	POST /api/cabang/{id}/po/{pid}/penerimaan       terima barang (Kepala Toko): stok naik, harga beli diperbarui
func Daftarkan(mux *http.ServeMux, l *auth.Layanan, s Store) {
	h := &handler{s: s, now: time.Now}
	cabang := auth.CabangPath("id")
	mux.Handle("POST /api/supplier", l.Wajib(auth.IzinSupplierKelola, http.HandlerFunc(h.buatSupplier)))
	mux.Handle("GET /api/supplier", l.Wajib(auth.IzinPembelianKelola, http.HandlerFunc(h.daftarSupplier)))
	mux.Handle("PUT /api/supplier/{sid}", l.Wajib(auth.IzinSupplierKelola, http.HandlerFunc(h.ubahSupplier)))
	mux.Handle("POST /api/cabang/{id}/po", l.WajibCabang(auth.IzinPembelianKelola, cabang, http.HandlerFunc(h.buatPO)))
	mux.Handle("GET /api/cabang/{id}/po", l.WajibCabang(auth.IzinPembelianKelola, cabang, http.HandlerFunc(h.daftarPO)))
	mux.Handle("GET /api/cabang/{id}/po/{pid}", l.WajibCabang(auth.IzinPembelianKelola, cabang, http.HandlerFunc(h.ambilPO)))
	mux.Handle("POST /api/cabang/{id}/po/{pid}/batal", l.WajibCabang(auth.IzinPembelianKelola, cabang, http.HandlerFunc(h.batalPO)))
	mux.Handle("POST /api/cabang/{id}/po/{pid}/penerimaan", l.WajibCabang(auth.IzinStokMasuk, cabang, http.HandlerFunc(h.terima)))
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
	case errors.Is(err, ErrSupplierTidakAda):
		tulisError(w, http.StatusNotFound, "supplier tidak ditemukan")
	case errors.Is(err, ErrCabangTidakAda):
		tulisError(w, http.StatusNotFound, "cabang tidak ditemukan")
	case errors.Is(err, ErrPOTidakAda):
		tulisError(w, http.StatusNotFound, "PO tidak ditemukan")
	case errors.Is(err, ErrSupplierNonaktif):
		tulisError(w, http.StatusUnprocessableEntity, "supplier tidak aktif")
	case errors.Is(err, ErrProdukTidakAda):
		tulisError(w, http.StatusUnprocessableEntity, "ada produk yang tidak ditemukan atau tidak aktif")
	case errors.Is(err, ErrItemBukanPO):
		tulisError(w, http.StatusUnprocessableEntity, "ada produk yang tidak termasuk dalam PO ini")
	case errors.Is(err, ErrQtyMelebihiSisa):
		tulisError(w, http.StatusUnprocessableEntity, "qty melebihi sisa yang belum diterima")
	case errors.Is(err, ErrPOSudahSelesai):
		tulisError(w, http.StatusConflict, "PO sudah diterima penuh atau dibatalkan")
	case errors.Is(err, ErrPOTidakBisaBatal):
		tulisError(w, http.StatusConflict, "hanya PO berstatus menunggu yang bisa dibatalkan")
	default:
		tulisError(w, http.StatusInternalServerError, "terjadi kesalahan server")
	}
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

func idPath(r *http.Request, nama string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(nama), 10, 64)
	return id, err == nil && id > 0
}

// teksValid memeriksa teks bebas: maksimal n karakter tanpa karakter kontrol.
func teksValid(s string, n int) bool {
	return utf8.RuneCountInString(s) <= n && strings.IndexFunc(s, unicode.IsControl) < 0
}

// ---------------------------------------------------------------- supplier

type reqSupplier struct {
	Nama    string `json:"nama"`
	Telepon string `json:"telepon"`
	Alamat  string `json:"alamat"`
	Aktif   *bool  `json:"aktif"`
}

// validasiSupplier mengembalikan data supplier dan pesan galat (kosong bila valid). Aktif nil dianggap
// true; pada pembuatan supplier selalu aktif, pada PUT klien wajib menyebutnya (lihat ubahSupplier).
func validasiSupplier(req reqSupplier) (DataSupplier, string) {
	d := DataSupplier{Nama: strings.TrimSpace(req.Nama), Telepon: strings.TrimSpace(req.Telepon),
		Alamat: strings.TrimSpace(req.Alamat), Aktif: req.Aktif == nil || *req.Aktif}
	switch {
	case d.Nama == "" || !teksValid(d.Nama, maksNama):
		return d, "nama wajib diisi, maksimal " + strconv.Itoa(maksNama) + " karakter tanpa karakter kontrol"
	case !teksValid(d.Telepon, maksTelepon):
		return d, "telepon maksimal " + strconv.Itoa(maksTelepon) + " karakter tanpa karakter kontrol"
	case !teksValid(d.Alamat, maksAlamat):
		return d, "alamat maksimal " + strconv.Itoa(maksAlamat) + " karakter tanpa karakter kontrol"
	}
	return d, ""
}

func (h *handler) buatSupplier(w http.ResponseWriter, r *http.Request) {
	var req reqSupplier
	if !baca(w, r, &req) {
		return
	}
	if req.Aktif != nil {
		tulisError(w, http.StatusBadRequest, "supplier baru selalu aktif; aktif hanya untuk PUT")
		return
	}
	d, pesan := validasiSupplier(req)
	if pesan != "" {
		tulisError(w, http.StatusBadRequest, pesan)
		return
	}
	s, err := h.s.BuatSupplier(r.Context(), d)
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	tulisJSON(w, http.StatusCreated, s)
}

func (h *handler) ubahSupplier(w http.ResponseWriter, r *http.Request) {
	id, ok := idPath(r, "sid")
	if !ok {
		tulisError(w, http.StatusBadRequest, "supplier tidak valid")
		return
	}
	var req reqSupplier
	if !baca(w, r, &req) {
		return
	}
	if req.Aktif == nil {
		tulisError(w, http.StatusBadRequest, "aktif wajib diisi")
		return
	}
	d, pesan := validasiSupplier(req)
	if pesan != "" {
		tulisError(w, http.StatusBadRequest, pesan)
		return
	}
	s, err := h.s.UbahSupplier(r.Context(), id, d)
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	tulisJSON(w, http.StatusOK, s)
}

func (h *handler) daftarSupplier(w http.ResponseWriter, r *http.Request) {
	var semua bool
	switch r.URL.Query().Get("aktif") {
	case "":
	case "semua":
		semua = true
	default:
		tulisError(w, http.StatusBadRequest, "aktif hanya boleh berisi semua")
		return
	}
	hasil, err := h.s.DaftarSupplier(r.Context(), semua)
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	if hasil == nil {
		hasil = []Supplier{}
	}
	tulisJSON(w, http.StatusOK, hasil)
}

// ---------------------------------------------------------------- PO

type reqItemPO struct {
	ProdukID  int64 `json:"produk_id"`
	Qty       int64 `json:"qty"`
	HargaBeli int64 `json:"harga_beli"`
}

type reqPO struct {
	SupplierID int64       `json:"supplier_id"`
	Item       []reqItemPO `json:"item"`
}

func validasiPO(req reqPO) ([]ItemPesanan, string) {
	if req.SupplierID <= 0 {
		return nil, "supplier_id tidak valid"
	}
	if n := len(req.Item); n < 1 || n > maksItem {
		return nil, "item wajib diisi, maksimal " + strconv.Itoa(maksItem) + " baris"
	}
	item := make([]ItemPesanan, len(req.Item))
	ada := make(map[int64]bool, len(req.Item))
	for i, it := range req.Item {
		switch {
		case it.ProdukID <= 0:
			return nil, "produk_id tidak valid"
		case it.Qty < 1 || it.Qty > maksQty:
			return nil, "qty harus antara 1 dan " + strconv.Itoa(maksQty)
		case it.HargaBeli < 1 || it.HargaBeli > maksHarga:
			return nil, "harga_beli harus antara 1 dan " + strconv.Itoa(maksHarga) + " rupiah"
		case ada[it.ProdukID]:
			return nil, "produk yang sama tidak boleh muncul dua kali; gabungkan qty-nya"
		}
		ada[it.ProdukID] = true
		item[i] = ItemPesanan{ProdukID: it.ProdukID, Qty: int(it.Qty), HargaBeli: it.HargaBeli}
	}
	return item, ""
}

func (h *handler) buatPO(w http.ResponseWriter, r *http.Request) {
	cabangID, _ := auth.CabangPath("id")(r) // sudah divalidasi WajibCabang
	var req reqPO
	if !baca(w, r, &req) {
		return
	}
	item, pesan := validasiPO(req)
	if pesan != "" {
		tulisError(w, http.StatusBadRequest, pesan)
		return
	}
	po, err := h.s.BuatPO(r.Context(), Pesanan{CabangID: cabangID, SupplierID: req.SupplierID,
		PembuatID: auth.PenggunaDari(r.Context()).ID, Waktu: h.now(), Item: item})
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	tulisJSON(w, http.StatusCreated, po)
}

func (h *handler) daftarPO(w http.ResponseWriter, r *http.Request) {
	cabangID, _ := auth.CabangPath("id")(r)
	status := r.URL.Query().Get("status")
	switch status {
	case "", StatusMenunggu, StatusDiterimaSebagian, StatusDiterima, StatusBatal:
	default:
		tulisError(w, http.StatusBadRequest, "status harus menunggu, diterima_sebagian, diterima, atau batal")
		return
	}
	hasil, err := h.s.DaftarPO(r.Context(), cabangID, status)
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	if hasil == nil {
		hasil = []PO{}
	}
	tulisJSON(w, http.StatusOK, hasil)
}

func (h *handler) ambilPO(w http.ResponseWriter, r *http.Request) {
	cabangID, _ := auth.CabangPath("id")(r)
	pid, ok := idPath(r, "pid")
	if !ok {
		tulisError(w, http.StatusBadRequest, "PO tidak valid")
		return
	}
	po, err := h.s.AmbilPO(r.Context(), cabangID, pid)
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	tulisJSON(w, http.StatusOK, po)
}

func (h *handler) batalPO(w http.ResponseWriter, r *http.Request) {
	cabangID, _ := auth.CabangPath("id")(r)
	pid, ok := idPath(r, "pid")
	if !ok {
		tulisError(w, http.StatusBadRequest, "PO tidak valid")
		return
	}
	po, err := h.s.BatalkanPO(r.Context(), cabangID, pid)
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	tulisJSON(w, http.StatusOK, po)
}

// ---------------------------------------------------------------- penerimaan

type reqItemTerima struct {
	ProdukID int64 `json:"produk_id"`
	Qty      int64 `json:"qty"`
}

type reqTerima struct {
	Item    []reqItemTerima `json:"item"`
	Catatan string          `json:"catatan"`
}

func validasiTerima(req reqTerima) ([]ItemTerima, string, string) {
	if n := len(req.Item); n < 1 || n > maksItem {
		return nil, "", "item wajib diisi, maksimal " + strconv.Itoa(maksItem) + " baris"
	}
	catatan := strings.TrimSpace(req.Catatan)
	if !teksValid(catatan, maksCatatan) {
		return nil, "", "catatan maksimal " + strconv.Itoa(maksCatatan) + " karakter tanpa karakter kontrol"
	}
	item := make([]ItemTerima, len(req.Item))
	ada := make(map[int64]bool, len(req.Item))
	for i, it := range req.Item {
		switch {
		case it.ProdukID <= 0:
			return nil, "", "produk_id tidak valid"
		case it.Qty < 1 || it.Qty > maksQty:
			return nil, "", "qty harus antara 1 dan " + strconv.Itoa(maksQty)
		case ada[it.ProdukID]:
			return nil, "", "produk yang sama tidak boleh muncul dua kali; gabungkan qty-nya"
		}
		ada[it.ProdukID] = true
		item[i] = ItemTerima{ProdukID: it.ProdukID, Qty: int(it.Qty)}
	}
	return item, catatan, ""
}

func (h *handler) terima(w http.ResponseWriter, r *http.Request) {
	cabangID, _ := auth.CabangPath("id")(r)
	pid, ok := idPath(r, "pid")
	if !ok {
		tulisError(w, http.StatusBadRequest, "PO tidak valid")
		return
	}
	var req reqTerima
	if !baca(w, r, &req) {
		return
	}
	item, catatan, pesan := validasiTerima(req)
	if pesan != "" {
		tulisError(w, http.StatusBadRequest, pesan)
		return
	}
	hasil, err := h.s.Terima(r.Context(), Penerimaan{CabangID: cabangID, POID: pid,
		PenerimaID: auth.PenggunaDari(r.Context()).ID, Waktu: h.now(), Catatan: catatan, Item: item})
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	tulisJSON(w, http.StatusCreated, hasil)
}

// ---------------------------------------------------------------- aturan bisnis (murni)

// BarisPO adalah item PO beserta sisa yang belum diterima (dibaca dengan kunci baris).
type BarisPO struct {
	ID          int64
	ProdukID    int64
	Qty         int
	QtyDiterima int
	HargaBeli   int64
}

// TotalPO menjumlahkan qty * harga beli seluruh item.
func TotalPO(item []ItemPesanan) int64 {
	var total int64
	for _, it := range item {
		total += int64(it.Qty) * it.HargaBeli
	}
	return total
}

// SusunPenerimaan memeriksa penerimaan terhadap PO dan menghasilkan baris penerimaan serta status PO
// sesudahnya. PO harus masih menunggu/diterima_sebagian, produk harus ada di PO, dan qty tidak boleh
// melebihi sisa. Harga beli selalu harga di PO; hasilnya menjadi harga beli terakhir produk.
func SusunPenerimaan(statusPO string, baris []BarisPO, terima []ItemTerima) ([]ItemDiterima, string, error) {
	if statusPO != StatusMenunggu && statusPO != StatusDiterimaSebagian {
		return nil, "", ErrPOSudahSelesai
	}
	if len(terima) == 0 {
		return nil, "", ErrPenerimaanKosong
	}
	baris = append([]BarisPO(nil), baris...) // salinan: qty_diterima dihitung ulang tanpa mengubah masukan
	dict := make(map[int64]*BarisPO, len(baris))
	for i := range baris {
		dict[baris[i].ProdukID] = &baris[i]
	}
	sudah := make(map[int64]bool, len(terima))
	out := make([]ItemDiterima, 0, len(terima))
	for _, t := range terima {
		b, ok := dict[t.ProdukID]
		switch {
		case !ok:
			return nil, "", ErrItemBukanPO
		case sudah[t.ProdukID]:
			return nil, "", ErrDuplikatItem
		case t.Qty < 1 || t.Qty > b.Qty-b.QtyDiterima:
			return nil, "", ErrQtyMelebihiSisa
		}
		sudah[t.ProdukID] = true
		out = append(out, ItemDiterima{POItemID: b.ID, ProdukID: b.ProdukID, Qty: t.Qty, HargaBeli: b.HargaBeli})
		b.QtyDiterima += t.Qty
	}
	status := StatusDiterima
	for _, b := range baris {
		if b.QtyDiterima < b.Qty {
			status = StatusDiterimaSebagian
			break
		}
	}
	return out, status, nil
}

// PeriksaBatal memastikan PO masih bisa dibatalkan: hanya yang belum ada penerimaan sama sekali.
func PeriksaBatal(statusPO string) error {
	if statusPO != StatusMenunggu {
		return ErrPOTidakBisaBatal
	}
	return nil
}

// NomorPO memformat PO-{kode cabang}-{YYMM}-{urut} (lihat migrasi/0001, butir 7).
func NomorPO(kode string, waktu time.Time, urut int) string {
	return fmt.Sprintf("PO-%s-%s-%04d", kode, PeriodePO(waktu), urut)
}

// PeriodePO adalah YYMM menurut hari kalender WIB, dipakai untuk urutan_dokumen.periode jenis 'po'.
func PeriodePO(waktu time.Time) string {
	return waktu.In(wib).Format(layoutPeriodePO)
}

// TanggalPO adalah tanggal kalender WIB (YYYY-MM-DD) untuk purchase_order.tanggal.
func TanggalPO(waktu time.Time) string {
	return waktu.In(wib).Format(layoutTanggal)
}
