package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

type kunciKonteks struct{}

// PenggunaDari mengambil pengguna terautentikasi yang dipasang oleh Wajib/WajibLogin.
func PenggunaDari(ctx context.Context) *Pengguna {
	u, _ := ctx.Value(kunciKonteks{}).(*Pengguna)
	return u
}

func tulisJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func tulisError(w http.ResponseWriter, status int, pesan string) {
	tulisJSON(w, status, map[string]string{"error": pesan})
}

func tokenBearer(r *http.Request) string {
	skema, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(skema, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// WajibLogin menolak (401) request tanpa token sesi yang sah, lalu memasang pengguna ke konteks.
func (l *Layanan) WajibLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := tokenBearer(r)
		if token == "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
			tulisError(w, http.StatusUnauthorized, "perlu login")
			return
		}
		u, err := l.Autentikasi(r.Context(), token)
		if err != nil {
			if errors.Is(err, ErrTokenInvalid) || errors.Is(err, ErrTokenKedaluwarsa) {
				w.Header().Set("WWW-Authenticate", "Bearer")
				tulisError(w, http.StatusUnauthorized, "token tidak valid atau kedaluwarsa")
				return
			}
			tulisError(w, http.StatusInternalServerError, "terjadi kesalahan server")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), kunciKonteks{}, u)))
	})
}

// Wajib menolak request (401 bila belum login, 403 bila peran tidak memegang izin).
func (l *Layanan) Wajib(izin Izin, next http.Handler) http.Handler {
	return l.WajibLogin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !PenggunaDari(r.Context()).Boleh(izin) {
			tulisError(w, http.StatusForbidden, "peran Anda tidak berhak melakukan ini")
			return
		}
		next.ServeHTTP(w, r)
	}))
}

// CabangPath membaca ID cabang dari path wildcard mux (mis. "/api/cabang/{id}/stok" -> CabangPath("id")).
func CabangPath(nama string) func(*http.Request) (int64, bool) {
	return func(r *http.Request) (int64, bool) {
		id, err := strconv.ParseInt(r.PathValue(nama), 10, 64)
		return id, err == nil && id > 0
	}
}

// WajibCabang seperti Wajib, ditambah pemeriksaan cabang: Kasir/Kepala Toko hanya boleh mengakses
// cabangnya sendiri, Owner semua cabang (403 bila tidak berhak, 400 bila ID cabang tidak terbaca).
// Pakai ini (bukan Wajib saja) untuk setiap endpoint yang membaca/menulis data per cabang.
func (l *Layanan) WajibCabang(izin Izin, cabang func(*http.Request) (int64, bool), next http.Handler) http.Handler {
	return l.Wajib(izin, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := cabang(r)
		if !ok {
			tulisError(w, http.StatusBadRequest, "cabang tidak valid")
			return
		}
		if !PenggunaDari(r.Context()).BolehCabang(id) {
			tulisError(w, http.StatusForbidden, "tidak berhak mengakses cabang ini")
			return
		}
		next.ServeHTTP(w, r)
	}))
}

// Daftarkan memasang POST /api/login dan GET /api/me pada mux.
func (l *Layanan) Daftarkan(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/login", l.handlerLogin)
	mux.Handle("GET /api/me", l.WajibLogin(http.HandlerFunc(handlerMe)))
}

type profil struct {
	ID           int64  `json:"id"`
	NamaPengguna string `json:"nama_pengguna"`
	NamaLengkap  string `json:"nama_lengkap"`
	Peran        Peran  `json:"peran"`
	CabangID     *int64 `json:"cabang_id"`
	Izin         []Izin `json:"izin"`
}

func profilDari(u *Pengguna) profil {
	izin := []Izin{}
	for i := range izinPeran[u.Peran] {
		izin = append(izin, i)
	}
	sort.Slice(izin, func(a, b int) bool { return izin[a] < izin[b] })
	return profil{ID: u.ID, NamaPengguna: u.NamaPengguna, NamaLengkap: u.NamaLengkap, Peran: u.Peran, CabangID: u.CabangID, Izin: izin}
}

func handlerMe(w http.ResponseWriter, r *http.Request) {
	tulisJSON(w, http.StatusOK, profilDari(PenggunaDari(r.Context())))
}

func (l *Layanan) handlerLogin(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var req struct {
		NamaPengguna string `json:"nama_pengguna"`
		KataSandi    string `json:"kata_sandi"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.NamaPengguna == "" || req.KataSandi == "" {
		tulisError(w, http.StatusBadRequest, "nama_pengguna dan kata_sandi wajib diisi")
		return
	}
	// Batas per IP melindungi CPU dari nama acak yang selalu baru (batas per akun tidak menangkapnya).
	ip := l.ipKlien(r)
	if sisa := l.batasIP.sisaKunci(ip); sisa > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(sisa/time.Second)+1))
		tulisError(w, http.StatusTooManyRequests, (&TerkunciError{Sisa: sisa}).Error())
		return
	}
	token, exp, u, err := l.Login(r.Context(), req.NamaPengguna, req.KataSandi)
	var terkunci *TerkunciError
	switch {
	case errors.As(err, &terkunci):
		w.Header().Set("Retry-After", strconv.Itoa(int(terkunci.Sisa/time.Second)+1))
		tulisError(w, http.StatusTooManyRequests, terkunci.Error())
	case errors.Is(err, ErrKredensial):
		l.batasIP.catatGagal(ip)
		tulisError(w, http.StatusUnauthorized, ErrKredensial.Error())
	case errors.Is(err, ErrSibuk):
		w.Header().Set("Retry-After", "1")
		tulisError(w, http.StatusServiceUnavailable, ErrSibuk.Error())
	case err != nil:
		tulisError(w, http.StatusInternalServerError, "terjadi kesalahan server")
	default:
		w.Header().Set("Cache-Control", "no-store")
		tulisJSON(w, http.StatusOK, map[string]any{"token": token, "kedaluwarsa": exp.UTC().Format(time.RFC3339), "pengguna": profilDari(u)})
	}
}
