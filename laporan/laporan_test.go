package laporan

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"app/auth"
)

// ---------------------------------------------------------------- store palsu

type storeMemori struct {
	baris     []BarisCabang
	kueri     []Kueri
	gagal     error
	panggilan int
}

func (s *storeMemori) Ringkas(_ context.Context, k Kueri) ([]BarisCabang, error) {
	s.panggilan++
	s.kueri = append(s.kueri, k)
	if s.gagal != nil {
		return nil, s.gagal
	}
	var out []BarisCabang
	for _, b := range s.baris {
		if k.CabangID == nil || *k.CabangID == b.CabangID {
			out = append(out, b)
		}
	}
	if k.CabangID != nil && len(out) == 0 {
		return nil, ErrCabangTidakAda
	}
	return out, nil
}

type storePengguna map[int64]*auth.Pengguna

func (s storePengguna) PenggunaByNama(_ context.Context, nama string) (*auth.Pengguna, error) {
	for _, u := range s {
		if u.NamaPengguna == nama {
			c := *u
			return &c, nil
		}
	}
	return nil, auth.ErrTidakDitemukan
}

func (s storePengguna) PenggunaByID(_ context.Context, id int64) (*auth.Pengguna, error) {
	if u, ok := s[id]; ok {
		c := *u
		return &c, nil
	}
	return nil, auth.ErrTidakDitemukan
}

func ptr(n int64) *int64 { return &n }

const (
	idKasir      = 1
	idKepalaToko = 2
	idOwner      = 3

	pathMei = "/api/laporan/laba?dari=2025-05-01&sampai=2025-05-31"
)

type env struct {
	mux   *http.ServeMux
	store *storeMemori
	token map[int64]string
}

func siapkan(t *testing.T) *env {
	t.Helper()
	pt, err := auth.NewPenanda(strings.Repeat("k", auth.MinPanjangRahasia))
	if err != nil {
		t.Fatal(err)
	}
	ps := storePengguna{
		idKasir:      {ID: idKasir, NamaPengguna: "rina.kasir", Peran: auth.PeranKasir, CabangID: ptr(1), Aktif: true},
		idKepalaToko: {ID: idKepalaToko, NamaPengguna: "budi.kepala", Peran: auth.PeranKepalaToko, CabangID: ptr(1), Aktif: true},
		idOwner:      {ID: idOwner, NamaPengguna: "wati.owner", Peran: auth.PeranOwner, Aktif: true},
	}
	l, err := auth.NewLayanan(ps, pt, auth.Opsi{Iterasi: 10})
	if err != nil {
		t.Fatal(err)
	}
	st := &storeMemori{baris: []BarisCabang{
		{CabangID: 1, Kode: "TU", Nama: "Toko Utama", Angka: Angka{JumlahTransaksi: 3, Omzet: 186_200, HPP: 149_000}},
		{CabangID: 2, Kode: "TB", Nama: "Toko Baru", Angka: Angka{JumlahTransaksi: 0}},
		{CabangID: 3, Kode: "TC", Nama: "Toko Rugi", Angka: Angka{JumlahTransaksi: 1, Omzet: 1_000, HPP: 1_500}},
	}}
	mux := http.NewServeMux()
	Daftarkan(mux, l, st)
	e := &env{mux: mux, store: st, token: map[int64]string{}}
	for id := range ps {
		e.token[id], _ = pt.Buat(id, time.Hour)
	}
	return e
}

func (e *env) get(id int64, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if id != 0 {
		req.Header.Set("Authorization", "Bearer "+e.token[id])
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

// ---------------------------------------------------------------- test

func TestAksesPerPeran(t *testing.T) {
	for _, c := range []struct {
		nama     string
		pengguna int64
		want     int
	}{
		{"tanpa login", 0, 401},
		{"kasir ditolak", idKasir, 403},
		{"kepala toko ditolak", idKepalaToko, 403},
		{"owner", idOwner, 200},
	} {
		t.Run(c.nama, func(t *testing.T) {
			e := siapkan(t)
			rec := e.get(c.pengguna, pathMei)
			if rec.Code != c.want {
				t.Fatalf("got %d, want %d; body=%s", rec.Code, c.want, rec.Body.String())
			}
			if c.want != 200 && e.store.panggilan != 0 {
				t.Error("store tidak boleh dipanggil untuk permintaan yang ditolak")
			}
		})
	}
}

func TestLaporanOwner(t *testing.T) {
	e := siapkan(t)
	rec := e.get(idOwner, pathMei)
	if rec.Code != 200 {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("laporan keuangan tidak boleh di-cache")
	}
	var got Laporan
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Dari != "2025-05-01" || got.Sampai != "2025-05-31" || len(got.Cabang) != 3 {
		t.Fatalf("laporan: %+v", got)
	}
	if b := got.Cabang[0]; b.LabaKotor != 37_200 || b.Omzet != 186_200 || b.HPP != 149_000 {
		t.Errorf("cabang 1: %+v", b)
	}
	if b := got.Cabang[1]; b.Omzet != 0 || b.HPP != 0 || b.LabaKotor != 0 {
		t.Errorf("cabang tanpa transaksi harus nol: %+v", b)
	}
	if b := got.Cabang[2]; b.LabaKotor != -500 {
		t.Errorf("laba kotor negatif harus dipertahankan: %+v", b)
	}
	if want := (Angka{JumlahTransaksi: 4, Omzet: 187_200, HPP: 150_500, LabaKotor: 36_700}); got.Total != want {
		t.Errorf("total = %+v, want %+v", got.Total, want)
	}

	// Batas periode: 1 Mei 00:00 WIB (= 30 April 17:00 UTC) sampai 1 Juni 00:00 WIB, eksklusif.
	k := e.store.kueri[0]
	if want := time.Date(2025, 4, 30, 17, 0, 0, 0, time.UTC); !k.Mulai.Equal(want) {
		t.Errorf("mulai = %s, want %s", k.Mulai, want)
	}
	if want := time.Date(2025, 5, 31, 17, 0, 0, 0, time.UTC); !k.Akhir.Equal(want) {
		t.Errorf("akhir = %s, want %s", k.Akhir, want)
	}
	if k.CabangID != nil {
		t.Errorf("tanpa cabang_id harus semua cabang, got %d", *k.CabangID)
	}
}

func TestFilterCabang(t *testing.T) {
	e := siapkan(t)
	rec := e.get(idOwner, pathMei+"&cabang_id=1")
	if rec.Code != 200 {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
	var got Laporan
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if len(got.Cabang) != 1 || got.Cabang[0].CabangID != 1 || got.Total.Omzet != 186_200 {
		t.Errorf("filter cabang 1: %+v", got)
	}
	if k := e.store.kueri[0]; k.CabangID == nil || *k.CabangID != 1 {
		t.Errorf("kueri cabang = %v", k.CabangID)
	}
	if rec := e.get(idOwner, pathMei+"&cabang_id=99"); rec.Code != 404 {
		t.Errorf("cabang tak ada: got %d, want 404", rec.Code)
	}
}

func TestParameterTidakValid(t *testing.T) {
	for nama, path := range map[string]string{
		"tanpa parameter":      "/api/laporan/laba",
		"tanpa sampai":         "/api/laporan/laba?dari=2025-05-01",
		"tanpa dari":           "/api/laporan/laba?sampai=2025-05-31",
		"format salah":         "/api/laporan/laba?dari=01-05-2025&sampai=2025-05-31",
		"tanggal tak ada":      "/api/laporan/laba?dari=2025-02-30&sampai=2025-03-01",
		"sampai sebelum dari":  "/api/laporan/laba?dari=2025-05-31&sampai=2025-05-01",
		"periode terlalu lama": "/api/laporan/laba?dari=2024-01-01&sampai=2025-12-31",
		"cabang bukan angka":   pathMei + "&cabang_id=x",
		"cabang nol":           pathMei + "&cabang_id=0",
		"cabang negatif":       pathMei + "&cabang_id=-1",
	} {
		t.Run(nama, func(t *testing.T) {
			e := siapkan(t)
			if rec := e.get(idOwner, path); rec.Code != 400 {
				t.Errorf("got %d, want 400; body=%s", rec.Code, rec.Body.String())
			}
			if e.store.panggilan != 0 {
				t.Error("store tidak boleh dipanggil untuk parameter tidak valid")
			}
		})
	}
}

func TestPeriodeSatuHariDanSetahun(t *testing.T) {
	if m, a, err := Periode("2025-05-10", "2025-05-10"); err != nil || a.Sub(m) != 24*time.Hour {
		t.Errorf("satu hari: %v %v %v", m, a, err)
	}
	if _, _, err := Periode("2025-01-01", "2025-12-31"); err != nil {
		t.Errorf("setahun penuh harus diterima: %v", err)
	}
	if _, _, err := Periode("2024-01-01", "2024-12-31"); err != nil {
		t.Errorf("tahun kabisat (366 hari) harus diterima: %v", err)
	}
}

func TestGalatStoreTidakDibocorkan(t *testing.T) {
	e := siapkan(t)
	e.store.gagal = errors.New("pq: koneksi ke 10.0.0.5 putus")
	rec := e.get(idOwner, pathMei)
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "10.0.0.5") {
		t.Errorf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestPeriodeKosongMenghasilkanDaftarKosong(t *testing.T) {
	e := siapkan(t)
	e.store.baris = nil
	rec := e.get(idOwner, pathMei)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"cabang":[]`) {
		t.Errorf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestJumlahkan(t *testing.T) {
	baris := []BarisCabang{
		{Angka: Angka{JumlahTransaksi: 2, Omzet: 100, HPP: 60}},
		{Angka: Angka{JumlahTransaksi: 1, Omzet: 10, HPP: 30}},
	}
	got := Jumlahkan(baris)
	if want := (Angka{JumlahTransaksi: 3, Omzet: 110, HPP: 90, LabaKotor: 20}); got != want {
		t.Errorf("total = %+v, want %+v", got, want)
	}
	if baris[0].LabaKotor != 40 || baris[1].LabaKotor != -20 {
		t.Errorf("laba kotor per baris: %+v", baris)
	}
}
