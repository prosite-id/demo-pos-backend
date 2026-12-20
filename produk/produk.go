// Package produk menyediakan API master produk dan harga (barcode, harga jual/beli, stok minimum).
//
// Master produk dan harga dikelola Owner (IzinProdukKelola/IzinHargaKelola) dan berlaku untuk semua
// cabang. Stok minimum dan harga jual khusus cabang disimpan di produk_cabang. Semua peran boleh
// membaca (IzinProdukLihat), tetapi harga beli (dasar HPP) hanya terlihat oleh pemegang
// IzinProdukKelola, dan produk nonaktif hanya terlihat oleh mereka juga.
//
// Paket ini tidak pernah mengubah produk_cabang.stok: saldo stok hanya boleh berubah bersama
// mutasi_stok (lihat migrasi/0001).
package produk

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"app/auth"
)

// Batas mengikuti constraint skema (char_length) dan INTEGER PostgreSQL.
const (
	maksBarcode = 50
	maksNama    = 200
	maksSatuan  = 20
	maksStokMin = 1<<31 - 1
	// maksHarga menjaga qty*harga (qty INTEGER) tetap muat di BIGINT pada perhitungan transaksi.
	maksHarga = 1_000_000_000

	bawaanLimit = 50
	maksLimit   = 200
	maksBody    = 8 << 10
)

var (
	ErrTidakDitemukan = errors.New("produk: tidak ditemukan")
	ErrBarcodeKembar  = errors.New("produk: barcode sudah dipakai")
)

// Produk adalah baris master produk. HargaBeli nil (tidak dikirim) untuk peran tanpa IzinProdukKelola.
type Produk struct {
	ID         int64     `json:"id"`
	Barcode    string    `json:"barcode"`
	Nama       string    `json:"nama"`
	Satuan     string    `json:"satuan"`
	HargaBeli  *int64    `json:"harga_beli,omitempty"`
	HargaJual  int64     `json:"harga_jual"`
	Aktif      bool      `json:"aktif"`
	DibuatPada time.Time `json:"dibuat_pada"`
	DiubahPada time.Time `json:"diubah_pada"`
}

// ProdukCabang adalah produk beserta pengaturan dan saldo di satu cabang.
// HargaJualCabang nil = memakai harga master; HargaJualEfektif adalah harga yang berlaku di cabang.
type ProdukCabang struct {
	ProdukID         int64  `json:"produk_id"`
	Barcode          string `json:"barcode"`
	Nama             string `json:"nama"`
	Satuan           string `json:"satuan"`
	Aktif            bool   `json:"aktif"`
	Stok             int    `json:"stok"`
	StokMinimum      int    `json:"stok_minimum"`
	StokRendah       bool   `json:"stok_rendah"`
	HargaJualMaster  int64  `json:"harga_jual_master"`
	HargaJualCabang  *int64 `json:"harga_jual_cabang"`
	HargaJualEfektif int64  `json:"harga_jual_efektif"`
}

// Baru adalah masukan pembuatan produk. StokMinimum diterapkan ke semua cabang aktif.
type Baru struct {
	Barcode     string
	Nama        string
	Satuan      string
	HargaBeli   int64
	HargaJual   int64
	StokMinimum int
}

// Perubahan adalah perubahan sebagian; field nil tidak diubah.
type Perubahan struct {
	Barcode   *string
	Nama      *string
	Satuan    *string
	HargaBeli *int64
	HargaJual *int64
	Aktif     *bool
}

// Pengaturan adalah pengaturan produk di satu cabang. HargaJual nil = pakai harga master.
type Pengaturan struct {
	StokMinimum int
	HargaJual   *int64
}

// Filter untuk daftar produk. Aktif nil = semua. Limit sudah dinormalkan oleh handler.
type Filter struct {
	Q          string
	Aktif      *bool
	StokRendah bool // hanya berlaku untuk DaftarCabang
	Limit      int
	Offset     int
}

// Store adalah akses data produk. Implementasi mengembalikan ErrTidakDitemukan / ErrBarcodeKembar.
// HargaBeli selalu diisi oleh Store; handler yang menyembunyikannya.
type Store interface {
	Buat(ctx context.Context, b Baru) (*Produk, error)
	// BuatBanyak membuat semua produk dalam satu transaksi (semua-atau-tidak-sama-sekali). Bila ada barcode
	// yang sudah dipakai, tidak ada yang disimpan dan barcode-barcode itu dikembalikan di kembar.
	BuatBanyak(ctx context.Context, bs []Baru) (kembar []string, err error)
	Ubah(ctx context.Context, id int64, p Perubahan) (*Produk, error)
	Ambil(ctx context.Context, id int64) (*Produk, error)
	AmbilBarcode(ctx context.Context, barcode string) (*Produk, error)
	Daftar(ctx context.Context, f Filter) ([]Produk, error)
	// AturCabang membuat/memperbarui baris produk_cabang tanpa menyentuh saldo stok.
	// ErrTidakDitemukan bila produk atau cabang tidak ada.
	AturCabang(ctx context.Context, cabangID, produkID int64, p Pengaturan) (*ProdukCabang, error)
	DaftarCabang(ctx context.Context, cabangID int64, f Filter) ([]ProdukCabang, error)
}

type handler struct {
	l *auth.Layanan
	s Store
}

// Daftarkan memasang endpoint produk pada mux; semuanya wajib login dan diperiksa izinnya.
func Daftarkan(mux *http.ServeMux, l *auth.Layanan, s Store) {
	h := &handler{l: l, s: s}
	cabang := auth.CabangPath("id")
	mux.Handle("POST /api/produk", l.Wajib(auth.IzinProdukKelola, http.HandlerFunc(h.buat)))
	mux.Handle("POST /api/produk/impor", l.Wajib(auth.IzinProdukKelola, http.HandlerFunc(h.impor)))
	mux.Handle("GET /api/produk", l.Wajib(auth.IzinProdukLihat, http.HandlerFunc(h.daftar)))
	mux.Handle("GET /api/produk/barcode/{barcode}", l.Wajib(auth.IzinProdukLihat, http.HandlerFunc(h.ambilBarcode)))
	mux.Handle("GET /api/produk/{id}", l.Wajib(auth.IzinProdukLihat, http.HandlerFunc(h.ambil)))
	mux.Handle("PATCH /api/produk/{id}", l.Wajib(auth.IzinProdukKelola, http.HandlerFunc(h.ubah)))
	mux.Handle("GET /api/cabang/{id}/produk", l.WajibCabang(auth.IzinProdukLihat, cabang, http.HandlerFunc(h.daftarCabang)))
	mux.Handle("PUT /api/cabang/{id}/produk/{produk_id}", l.WajibCabang(auth.IzinProdukKelola, cabang, http.HandlerFunc(h.aturCabang)))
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
	case errors.Is(err, ErrTidakDitemukan):
		tulisError(w, http.StatusNotFound, "produk atau cabang tidak ditemukan")
	case errors.Is(err, ErrBarcodeKembar):
		tulisError(w, http.StatusConflict, "barcode sudah dipakai produk lain")
	default:
		tulisError(w, http.StatusInternalServerError, "terjadi kesalahan server")
	}
}

// baca mendekode body JSON ketat (satu objek, tanpa field tak dikenal, maks 8 KB).
func baca(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maksBody)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		tulisError(w, http.StatusBadRequest, "body JSON tidak valid")
		return false
	}
	if d.More() {
		tulisError(w, http.StatusBadRequest, "body JSON tidak valid")
		return false
	}
	return true
}

func idPath(r *http.Request, nama string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(nama), 10, 64)
	return id, err == nil && id > 0
}

func bolehKelola(r *http.Request) bool {
	return auth.PenggunaDari(r.Context()).Boleh(auth.IzinProdukKelola)
}

func bolehHarga(r *http.Request) bool {
	return auth.PenggunaDari(r.Context()).Boleh(auth.IzinHargaKelola)
}

// ---------------------------------------------------------------- validasi

func ada(s string, fungsi func(rune) bool) bool {
	for _, c := range s {
		if fungsi(c) {
			return true
		}
	}
	return false
}

func validBarcode(s string) (string, string) {
	s = strings.TrimSpace(s)
	n := utf8.RuneCountInString(s)
	switch {
	case n < 1 || n > maksBarcode:
		return "", "barcode wajib diisi, maksimal 50 karakter"
	case ada(s, func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) }):
		return "", "barcode tidak boleh mengandung spasi atau karakter kontrol"
	}
	return s, ""
}

func validTeks(s, label string, maks int) (string, string) {
	s = strings.TrimSpace(s)
	n := utf8.RuneCountInString(s)
	switch {
	case n < 1 || n > maks:
		return "", label + " wajib diisi, maksimal " + strconv.Itoa(maks) + " karakter"
	case ada(s, unicode.IsControl):
		return "", label + " tidak boleh mengandung karakter kontrol"
	}
	return s, ""
}

func validHarga(n int64, label string) string {
	if n < 0 || n > maksHarga {
		return label + " harus antara 0 dan " + strconv.Itoa(maksHarga) + " rupiah"
	}
	return ""
}

func validStokMin(n int64) string {
	if n < 0 || n > maksStokMin {
		return "stok_minimum harus bilangan bulat 0 atau lebih"
	}
	return ""
}

// ---------------------------------------------------------------- tampilan

func lihat(r *http.Request, p *Produk) *Produk {
	c := *p
	if !bolehKelola(r) {
		c.HargaBeli = nil
	}
	return &c
}

func lihatDaftar(r *http.Request, ps []Produk) []Produk {
	out := make([]Produk, len(ps))
	for i := range ps {
		out[i] = *lihat(r, &ps[i])
	}
	return out
}

// filterDari membaca ?q, ?aktif, ?limit, ?offset, ?stok_rendah. Peran tanpa IzinProdukKelola
// selalu hanya melihat produk aktif.
func filterDari(r *http.Request) (Filter, string) {
	q := r.URL.Query()
	f := Filter{Q: strings.TrimSpace(q.Get("q")), Limit: bawaanLimit}
	if utf8.RuneCountInString(f.Q) > maksNama {
		return f, "q terlalu panjang"
	}
	if v := q.Get("aktif"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return f, "aktif harus true atau false"
		}
		f.Aktif = &b
	}
	if v := q.Get("stok_rendah"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return f, "stok_rendah harus true atau false"
		}
		f.StokRendah = b
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maksLimit {
			return f, "limit harus 1 sampai " + strconv.Itoa(maksLimit)
		}
		f.Limit = n
	}
	if v := q.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return f, "offset harus 0 atau lebih"
		}
		f.Offset = n
	}
	if !bolehKelola(r) {
		aktif := true
		f.Aktif = &aktif
	}
	return f, ""
}

// ---------------------------------------------------------------- handler

type reqBuat struct {
	Barcode     string `json:"barcode"`
	Nama        string `json:"nama"`
	Satuan      string `json:"satuan"`
	HargaBeli   int64  `json:"harga_beli"`
	HargaJual   int64  `json:"harga_jual"`
	StokMinimum int64  `json:"stok_minimum"`
}

func (h *handler) buat(w http.ResponseWriter, r *http.Request) {
	if !bolehHarga(r) {
		tulisError(w, http.StatusForbidden, "peran Anda tidak berhak mengatur harga")
		return
	}
	var req reqBuat
	if !baca(w, r, &req) {
		return
	}
	if req.Satuan == "" {
		req.Satuan = "pcs"
	}
	var b Baru
	var pesan string
	if b.Barcode, pesan = validBarcode(req.Barcode); pesan != "" {
		tulisError(w, http.StatusBadRequest, pesan)
		return
	}
	if b.Nama, pesan = validTeks(req.Nama, "nama", maksNama); pesan != "" {
		tulisError(w, http.StatusBadRequest, pesan)
		return
	}
	if b.Satuan, pesan = validTeks(req.Satuan, "satuan", maksSatuan); pesan != "" {
		tulisError(w, http.StatusBadRequest, pesan)
		return
	}
	for _, c := range []string{validHarga(req.HargaBeli, "harga_beli"), validHarga(req.HargaJual, "harga_jual"), validStokMin(req.StokMinimum)} {
		if c != "" {
			tulisError(w, http.StatusBadRequest, c)
			return
		}
	}
	b.HargaBeli, b.HargaJual, b.StokMinimum = req.HargaBeli, req.HargaJual, int(req.StokMinimum)
	p, err := h.s.Buat(r.Context(), b)
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	tulisJSON(w, http.StatusCreated, lihat(r, p))
}

type reqUbah struct {
	Barcode   *string `json:"barcode"`
	Nama      *string `json:"nama"`
	Satuan    *string `json:"satuan"`
	HargaBeli *int64  `json:"harga_beli"`
	HargaJual *int64  `json:"harga_jual"`
	Aktif     *bool   `json:"aktif"`
}

func (h *handler) ubah(w http.ResponseWriter, r *http.Request) {
	id, ok := idPath(r, "id")
	if !ok {
		tulisError(w, http.StatusBadRequest, "id produk tidak valid")
		return
	}
	var req reqUbah
	if !baca(w, r, &req) {
		return
	}
	if req == (reqUbah{}) {
		tulisError(w, http.StatusBadRequest, "tidak ada field yang diubah")
		return
	}
	if (req.HargaBeli != nil || req.HargaJual != nil) && !bolehHarga(r) {
		tulisError(w, http.StatusForbidden, "peran Anda tidak berhak mengatur harga")
		return
	}
	p := Perubahan{Aktif: req.Aktif}
	var pesan string
	if req.Barcode != nil {
		v, m := validBarcode(*req.Barcode)
		p.Barcode, pesan = &v, m
	}
	if pesan == "" && req.Nama != nil {
		v, m := validTeks(*req.Nama, "nama", maksNama)
		p.Nama, pesan = &v, m
	}
	if pesan == "" && req.Satuan != nil {
		v, m := validTeks(*req.Satuan, "satuan", maksSatuan)
		p.Satuan, pesan = &v, m
	}
	if pesan == "" && req.HargaBeli != nil {
		p.HargaBeli, pesan = req.HargaBeli, validHarga(*req.HargaBeli, "harga_beli")
	}
	if pesan == "" && req.HargaJual != nil {
		p.HargaJual, pesan = req.HargaJual, validHarga(*req.HargaJual, "harga_jual")
	}
	if pesan != "" {
		tulisError(w, http.StatusBadRequest, pesan)
		return
	}
	hasil, err := h.s.Ubah(r.Context(), id, p)
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	tulisJSON(w, http.StatusOK, lihat(r, hasil))
}

// tampilkanSatu menulis produk; produk nonaktif disamarkan sebagai 404 bagi peran tanpa IzinProdukKelola.
func tampilkanSatu(w http.ResponseWriter, r *http.Request, p *Produk, err error) {
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	if !p.Aktif && !bolehKelola(r) {
		tulisErrorStore(w, ErrTidakDitemukan)
		return
	}
	tulisJSON(w, http.StatusOK, lihat(r, p))
}

func (h *handler) ambil(w http.ResponseWriter, r *http.Request) {
	id, ok := idPath(r, "id")
	if !ok {
		tulisError(w, http.StatusBadRequest, "id produk tidak valid")
		return
	}
	p, err := h.s.Ambil(r.Context(), id)
	tampilkanSatu(w, r, p, err)
}

func (h *handler) ambilBarcode(w http.ResponseWriter, r *http.Request) {
	barcode, pesan := validBarcode(r.PathValue("barcode"))
	if pesan != "" {
		tulisError(w, http.StatusBadRequest, pesan)
		return
	}
	p, err := h.s.AmbilBarcode(r.Context(), barcode)
	tampilkanSatu(w, r, p, err)
}

func (h *handler) daftar(w http.ResponseWriter, r *http.Request) {
	f, pesan := filterDari(r)
	if pesan != "" {
		tulisError(w, http.StatusBadRequest, pesan)
		return
	}
	ps, err := h.s.Daftar(r.Context(), f)
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	tulisJSON(w, http.StatusOK, map[string]any{"produk": lihatDaftar(r, ps), "limit": f.Limit, "offset": f.Offset})
}

func (h *handler) daftarCabang(w http.ResponseWriter, r *http.Request) {
	cabangID, _ := auth.CabangPath("id")(r) // sudah divalidasi WajibCabang
	f, pesan := filterDari(r)
	if pesan != "" {
		tulisError(w, http.StatusBadRequest, pesan)
		return
	}
	ps, err := h.s.DaftarCabang(r.Context(), cabangID, f)
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	if ps == nil {
		ps = []ProdukCabang{}
	}
	tulisJSON(w, http.StatusOK, map[string]any{"produk": ps, "limit": f.Limit, "offset": f.Offset})
}

// reqCabang: stok_minimum wajib; harga_jual null/tidak ada = pakai harga master (PUT mengganti seluruh pengaturan).
type reqCabang struct {
	StokMinimum *int64 `json:"stok_minimum"`
	HargaJual   *int64 `json:"harga_jual"`
}

func (h *handler) aturCabang(w http.ResponseWriter, r *http.Request) {
	cabangID, _ := auth.CabangPath("id")(r) // sudah divalidasi WajibCabang
	produkID, ok := idPath(r, "produk_id")
	if !ok {
		tulisError(w, http.StatusBadRequest, "id produk tidak valid")
		return
	}
	var req reqCabang
	if !baca(w, r, &req) {
		return
	}
	if req.StokMinimum == nil {
		tulisError(w, http.StatusBadRequest, "stok_minimum wajib diisi")
		return
	}
	if pesan := validStokMin(*req.StokMinimum); pesan != "" {
		tulisError(w, http.StatusBadRequest, pesan)
		return
	}
	if req.HargaJual != nil {
		if !bolehHarga(r) {
			tulisError(w, http.StatusForbidden, "peran Anda tidak berhak mengatur harga")
			return
		}
		if pesan := validHarga(*req.HargaJual, "harga_jual"); pesan != "" {
			tulisError(w, http.StatusBadRequest, pesan)
			return
		}
	}
	pc, err := h.s.AturCabang(r.Context(), cabangID, produkID, Pengaturan{StokMinimum: int(*req.StokMinimum), HargaJual: req.HargaJual})
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	tulisJSON(w, http.StatusOK, pc)
}
