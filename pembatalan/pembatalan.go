// Package pembatalan menyediakan API void/refund transaksi penjualan dengan persetujuan supervisor.
//
// Alur dua langkah (lihat tabel permintaan_pembatalan di migrasi/0001, butir 3):
//  1. Kasir mengajukan void/refund penuh atas transaksi berstatus selesai (IzinPembatalanAjukan).
//  2. Supervisor memutuskan: Kepala Toko/Owner dengan akunnya sendiri (IzinPembatalanSetujui), atau
//     Kasir yang mengirim nama pengguna + PIN supervisor di tempat (auth.Layanan.VerifikasiSupervisor).
//     Supervisor tidak boleh memutuskan permintaan yang ia ajukan sendiri.
//
// Saat disetujui, dalam satu transaksi DB: status transaksi menjadi void/refund, stok setiap item
// dikembalikan ke cabang bersama satu baris mutasi_stok 'pembatalan_penjualan' per produk, dan
// penyetuju dicatat di permintaan_pembatalan.diputuskan_oleh (juga mutasi_stok.dibuat_oleh).
// Omzet tidak punya tabel sendiri: laporan menghitungnya dari transaksi berstatus 'selesai', jadi
// transaksi yang di-void/refund otomatis keluar dari omzet; Penyesuaian.OmzetDikurangi melaporkan nilainya.
// Hanya pembatalan penuh yang didukung. Refund mengembalikan barang, jadi stok ikut kembali.
package pembatalan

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

const (
	maksTeks = 500
	maksPIN  = 64
	maksBody = 4 << 10
)

const (
	JenisVoid   = "void"
	JenisRefund = "refund"

	StatusMenunggu  = "menunggu"
	StatusDisetujui = "disetujui"
	StatusDitolak   = "ditolak"

	statusTransaksiSelesai = "selesai"
)

var (
	ErrTransaksiTidakAda     = errors.New("pembatalan: transaksi tidak ditemukan di cabang ini")
	ErrTransaksiBukanSelesai = errors.New("pembatalan: hanya transaksi berstatus selesai yang bisa di-void/refund")
	ErrSudahAdaPermintaan    = errors.New("pembatalan: transaksi ini sudah punya permintaan yang menunggu keputusan")
	ErrPermintaanTidakAda    = errors.New("pembatalan: permintaan tidak ditemukan di cabang ini")
	ErrSudahDiputuskan       = errors.New("pembatalan: permintaan sudah diputuskan")
	ErrPenyetujuPeminta      = errors.New("pembatalan: permintaan tidak boleh diputuskan oleh peminta sendiri")
)

// Pengajuan adalah masukan Store.Ajukan yang sudah divalidasi bentuknya.
type Pengajuan struct {
	CabangID    int64
	TransaksiID int64
	Jenis       string
	Alasan      string
	PemintaID   int64
	Waktu       time.Time
}

// Putusan adalah masukan Store.Putuskan. PenyetujuID sudah terautentikasi (akun sendiri atau PIN).
type Putusan struct {
	CabangID     int64
	PermintaanID int64
	Setujui      bool
	Catatan      string
	PenyetujuID  int64
	Waktu        time.Time
}

// StokKembali adalah stok satu produk yang dikembalikan oleh pembatalan.
type StokKembali struct {
	ProdukID    int64 `json:"produk_id"`
	Qty         int   `json:"qty"`
	StokSetelah int   `json:"stok_setelah"`
}

// Penyesuaian merangkum dampak persetujuan pada stok dan omzet.
type Penyesuaian struct {
	StatusTransaksi string        `json:"status_transaksi"`
	OmzetDikurangi  int64         `json:"omzet_dikurangi"`
	Stok            []StokKembali `json:"stok"`
}

// Permintaan adalah satu permintaan void/refund. Tidak memuat harga beli.
type Permintaan struct {
	ID               int64        `json:"id"`
	TransaksiID      int64        `json:"transaksi_id"`
	NomorTransaksi   string       `json:"nomor_transaksi"`
	Jenis            string       `json:"jenis"`
	Nominal          int64        `json:"nominal"`
	Alasan           string       `json:"alasan"`
	Status           string       `json:"status"`
	DimintaOleh      int64        `json:"diminta_oleh"`
	DimintaPada      time.Time    `json:"diminta_pada"`
	DiputuskanOleh   *int64       `json:"diputuskan_oleh"`
	DiputuskanPada   *time.Time   `json:"diputuskan_pada"`
	CatatanKeputusan string       `json:"catatan_keputusan,omitempty"`
	Penyesuaian      *Penyesuaian `json:"penyesuaian,omitempty"`
}

// Store menyimpan pengajuan dan keputusan secara atomik. Error domain: ErrTransaksiTidakAda,
// ErrTransaksiBukanSelesai, ErrSudahAdaPermintaan, ErrPermintaanTidakAda, ErrSudahDiputuskan,
// ErrPenyetujuPeminta. Daftar mengurutkan dari yang terbaru; status kosong berarti semua status.
type Store interface {
	Ajukan(ctx context.Context, p Pengajuan) (*Permintaan, error)
	Putuskan(ctx context.Context, p Putusan) (*Permintaan, error)
	Daftar(ctx context.Context, cabangID int64, status string) ([]Permintaan, error)
}

type handler struct {
	l   *auth.Layanan
	s   Store
	now func() time.Time
}

// Daftarkan memasang:
//
//	POST /api/cabang/{id}/transaksi/{tid}/pembatalan  ajukan (Kasir, cabang sendiri)
//	GET  /api/cabang/{id}/pembatalan?status=          daftar permintaan (Kepala Toko/Owner), bawaan status menunggu
//	POST /api/cabang/{id}/pembatalan/{pid}/putusan    setujui/tolak (supervisor, atau Kasir dengan PIN supervisor)
func Daftarkan(mux *http.ServeMux, l *auth.Layanan, s Store) {
	h := &handler{l: l, s: s, now: time.Now}
	cabang := auth.CabangPath("id")
	mux.Handle("POST /api/cabang/{id}/transaksi/{tid}/pembatalan", l.WajibCabang(auth.IzinPembatalanAjukan, cabang, http.HandlerFunc(h.ajukan)))
	mux.Handle("GET /api/cabang/{id}/pembatalan", l.WajibCabang(auth.IzinPembatalanSetujui, cabang, http.HandlerFunc(h.daftar)))
	mux.Handle("POST /api/cabang/{id}/pembatalan/{pid}/putusan", l.WajibLogin(http.HandlerFunc(h.putuskan)))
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
	case errors.Is(err, ErrTransaksiTidakAda):
		tulisError(w, http.StatusNotFound, "transaksi tidak ditemukan")
	case errors.Is(err, ErrPermintaanTidakAda):
		tulisError(w, http.StatusNotFound, "permintaan pembatalan tidak ditemukan")
	case errors.Is(err, ErrTransaksiBukanSelesai):
		tulisError(w, http.StatusConflict, "hanya transaksi berstatus selesai yang bisa di-void/refund")
	case errors.Is(err, ErrSudahAdaPermintaan):
		tulisError(w, http.StatusConflict, "transaksi ini sudah punya permintaan yang menunggu keputusan")
	case errors.Is(err, ErrSudahDiputuskan):
		tulisError(w, http.StatusConflict, "permintaan sudah diputuskan")
	case errors.Is(err, ErrPenyetujuPeminta):
		tulisError(w, http.StatusForbidden, "permintaan tidak boleh diputuskan oleh peminta sendiri")
	default:
		tulisError(w, http.StatusInternalServerError, "terjadi kesalahan server")
	}
}

// baca mendekode body JSON ketat (satu objek, tanpa field tak dikenal, maks 4 KB).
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

// teksValid memeriksa teks bebas: maksimal 500 karakter tanpa karakter kontrol.
func teksValid(s string) bool {
	return utf8.RuneCountInString(s) <= maksTeks && strings.IndexFunc(s, unicode.IsControl) < 0
}

type reqAjukan struct {
	Jenis  string `json:"jenis"`
	Alasan string `json:"alasan"`
}

func (h *handler) ajukan(w http.ResponseWriter, r *http.Request) {
	cabangID, _ := auth.CabangPath("id")(r) // sudah divalidasi WajibCabang
	tid, ok := idPath(r, "tid")
	if !ok {
		tulisError(w, http.StatusBadRequest, "transaksi tidak valid")
		return
	}
	var req reqAjukan
	if !baca(w, r, &req) {
		return
	}
	alasan := strings.TrimSpace(req.Alasan)
	switch {
	case req.Jenis != JenisVoid && req.Jenis != JenisRefund:
		tulisError(w, http.StatusBadRequest, "jenis harus void atau refund")
		return
	case alasan == "" || !teksValid(alasan):
		tulisError(w, http.StatusBadRequest, "alasan wajib diisi, maksimal 500 karakter tanpa karakter kontrol")
		return
	}
	p, err := h.s.Ajukan(r.Context(), Pengajuan{
		CabangID: cabangID, TransaksiID: tid, Jenis: req.Jenis, Alasan: alasan,
		PemintaID: auth.PenggunaDari(r.Context()).ID, Waktu: h.now(),
	})
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	tulisJSON(w, http.StatusCreated, p)
}

func (h *handler) daftar(w http.ResponseWriter, r *http.Request) {
	cabangID, _ := auth.CabangPath("id")(r)
	status := r.URL.Query().Get("status")
	switch status {
	case "":
		status = StatusMenunggu
	case "semua":
		status = ""
	case StatusMenunggu, StatusDisetujui, StatusDitolak:
	default:
		tulisError(w, http.StatusBadRequest, "status harus menunggu, disetujui, ditolak, atau semua")
		return
	}
	hasil, err := h.s.Daftar(r.Context(), cabangID, status)
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	if hasil == nil {
		hasil = []Permintaan{}
	}
	tulisJSON(w, http.StatusOK, hasil)
}

type reqPutusan struct {
	Keputusan      string `json:"keputusan"`
	Catatan        string `json:"catatan"`
	NamaSupervisor string `json:"nama_supervisor"`
	PIN            string `json:"pin"`
}

// penyetuju menentukan siapa yang memutuskan: pemanggil sendiri bila ia supervisor, atau supervisor
// yang PIN-nya dikirim kasir. Mengembalikan false setelah menulis respons galat.
func (h *handler) penyetuju(w http.ResponseWriter, r *http.Request, u *auth.Pengguna, req reqPutusan) (*auth.Pengguna, bool) {
	if u.Boleh(auth.IzinPembatalanSetujui) {
		if req.NamaSupervisor != "" || req.PIN != "" {
			tulisError(w, http.StatusBadRequest, "nama_supervisor dan pin hanya untuk Kasir; supervisor memutuskan dengan akunnya sendiri")
			return nil, false
		}
		return u, true
	}
	if req.NamaSupervisor == "" || req.PIN == "" || len(req.PIN) > maksPIN {
		tulisError(w, http.StatusBadRequest, "nama_supervisor dan pin wajib diisi")
		return nil, false
	}
	s, err := h.l.VerifikasiSupervisor(r.Context(), u, req.NamaSupervisor, req.PIN)
	var terkunci *auth.TerkunciError
	switch {
	case err == nil:
		return s, true
	case errors.As(err, &terkunci):
		w.Header().Set("Retry-After", strconv.Itoa(int(terkunci.Sisa/time.Second)+1))
		tulisError(w, http.StatusTooManyRequests, terkunci.Error())
	case errors.Is(err, auth.ErrKredensial):
		tulisError(w, http.StatusForbidden, "akun atau PIN supervisor tidak valid")
	case errors.Is(err, auth.ErrSibuk):
		w.Header().Set("Retry-After", "1")
		tulisError(w, http.StatusServiceUnavailable, auth.ErrSibuk.Error())
	default:
		tulisError(w, http.StatusInternalServerError, "terjadi kesalahan server")
	}
	return nil, false
}

func (h *handler) putuskan(w http.ResponseWriter, r *http.Request) {
	u := auth.PenggunaDari(r.Context())
	cabangID, ok := auth.CabangPath("id")(r)
	switch {
	case !ok:
		tulisError(w, http.StatusBadRequest, "cabang tidak valid")
		return
	case !u.Boleh(auth.IzinPembatalanSetujui) && !u.Boleh(auth.IzinPembatalanAjukan):
		tulisError(w, http.StatusForbidden, "peran Anda tidak berhak melakukan ini")
		return
	case !u.BolehCabang(cabangID):
		tulisError(w, http.StatusForbidden, "tidak berhak mengakses cabang ini")
		return
	}
	pid, ok := idPath(r, "pid")
	if !ok {
		tulisError(w, http.StatusBadRequest, "permintaan tidak valid")
		return
	}
	var req reqPutusan
	if !baca(w, r, &req) {
		return
	}
	catatan := strings.TrimSpace(req.Catatan)
	switch {
	case req.Keputusan != "setujui" && req.Keputusan != "tolak":
		tulisError(w, http.StatusBadRequest, "keputusan harus setujui atau tolak")
		return
	case !teksValid(catatan):
		tulisError(w, http.StatusBadRequest, "catatan maksimal 500 karakter tanpa karakter kontrol")
		return
	}
	s, ok := h.penyetuju(w, r, u, req)
	if !ok {
		return
	}
	p, err := h.s.Putuskan(r.Context(), Putusan{
		CabangID: cabangID, PermintaanID: pid, Setujui: req.Keputusan == "setujui",
		Catatan: catatan, PenyetujuID: s.ID, Waktu: h.now(),
	})
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	tulisJSON(w, http.StatusOK, p)
}

// ---------------------------------------------------------------- aturan bisnis (murni)

// PeriksaPengajuan memastikan transaksi masih bisa diajukan pembatalan.
func PeriksaPengajuan(statusTransaksi string, adaMenunggu bool) error {
	switch {
	case statusTransaksi != statusTransaksiSelesai:
		return ErrTransaksiBukanSelesai
	case adaMenunggu:
		return ErrSudahAdaPermintaan
	}
	return nil
}

// PeriksaPutusan memastikan permintaan masih menunggu, penyetuju bukan peminta, dan (untuk persetujuan)
// transaksi masih selesai.
func PeriksaPutusan(statusPermintaan string, dimintaOleh, penyetujuID int64, setujui bool, statusTransaksi string) error {
	switch {
	case statusPermintaan != StatusMenunggu:
		return ErrSudahDiputuskan
	case dimintaOleh == penyetujuID:
		return ErrPenyetujuPeminta
	case setujui && statusTransaksi != statusTransaksiSelesai:
		return ErrTransaksiBukanSelesai
	}
	return nil
}
