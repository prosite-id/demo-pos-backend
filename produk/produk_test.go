package produk

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"app/auth"
)

// ---------------------------------------------------------------- store palsu

type storeMemori struct {
	produk    map[int64]*Produk
	cabang    map[[2]int64]*Pengaturan // (cabang, produk)
	cabangAda map[int64]bool
	urut      int64
	filter    Filter // filter terakhir yang diterima Daftar/DaftarCabang
	gagal     error  // bila diisi, semua operasi mengembalikan error ini
}

func baruStore() *storeMemori {
	return &storeMemori{
		produk:    map[int64]*Produk{},
		cabang:    map[[2]int64]*Pengaturan{},
		cabangAda: map[int64]bool{1: true, 2: true},
	}
}

func (s *storeMemori) kembar(barcode string, kecuali int64) bool {
	for _, p := range s.produk {
		if p.Barcode == barcode && p.ID != kecuali {
			return true
		}
	}
	return false
}

func (s *storeMemori) Buat(_ context.Context, b Baru) (*Produk, error) {
	if s.gagal != nil {
		return nil, s.gagal
	}
	if s.kembar(b.Barcode, 0) {
		return nil, ErrBarcodeKembar
	}
	s.urut++
	hb := b.HargaBeli
	p := &Produk{ID: s.urut, Barcode: b.Barcode, Nama: b.Nama, Satuan: b.Satuan, HargaBeli: &hb, HargaJual: b.HargaJual, Aktif: true, DibuatPada: time.Now(), DiubahPada: time.Now()}
	s.produk[p.ID] = p
	for c := range s.cabangAda {
		s.cabang[[2]int64{c, p.ID}] = &Pengaturan{StokMinimum: b.StokMinimum}
	}
	c := *p
	return &c, nil
}

func (s *storeMemori) BuatBanyak(ctx context.Context, bs []Baru) ([]string, error) {
	if s.gagal != nil {
		return nil, s.gagal
	}
	var kembar []string
	for _, b := range bs {
		if s.kembar(b.Barcode, 0) {
			kembar = append(kembar, b.Barcode)
		}
	}
	if len(kembar) > 0 {
		return kembar, nil
	}
	for _, b := range bs {
		if _, err := s.Buat(ctx, b); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (s *storeMemori) Ubah(_ context.Context, id int64, u Perubahan) (*Produk, error) {
	if s.gagal != nil {
		return nil, s.gagal
	}
	p, ok := s.produk[id]
	if !ok {
		return nil, ErrTidakDitemukan
	}
	if u.Barcode != nil {
		if s.kembar(*u.Barcode, id) {
			return nil, ErrBarcodeKembar
		}
		p.Barcode = *u.Barcode
	}
	if u.Nama != nil {
		p.Nama = *u.Nama
	}
	if u.Satuan != nil {
		p.Satuan = *u.Satuan
	}
	if u.HargaBeli != nil {
		p.HargaBeli = u.HargaBeli
	}
	if u.HargaJual != nil {
		p.HargaJual = *u.HargaJual
	}
	if u.Aktif != nil {
		p.Aktif = *u.Aktif
	}
	c := *p
	return &c, nil
}

func (s *storeMemori) Ambil(_ context.Context, id int64) (*Produk, error) {
	if s.gagal != nil {
		return nil, s.gagal
	}
	if p, ok := s.produk[id]; ok {
		c := *p
		return &c, nil
	}
	return nil, ErrTidakDitemukan
}

func (s *storeMemori) AmbilBarcode(_ context.Context, barcode string) (*Produk, error) {
	if s.gagal != nil {
		return nil, s.gagal
	}
	for _, p := range s.produk {
		if p.Barcode == barcode {
			c := *p
			return &c, nil
		}
	}
	return nil, ErrTidakDitemukan
}

func (s *storeMemori) Daftar(_ context.Context, f Filter) ([]Produk, error) {
	if s.gagal != nil {
		return nil, s.gagal
	}
	s.filter = f
	out := []Produk{}
	for id := int64(1); id <= s.urut; id++ {
		p := s.produk[id]
		if f.Aktif != nil && p.Aktif != *f.Aktif {
			continue
		}
		out = append(out, *p)
	}
	return out, nil
}

func (s *storeMemori) AturCabang(_ context.Context, cabangID, produkID int64, p Pengaturan) (*ProdukCabang, error) {
	if s.gagal != nil {
		return nil, s.gagal
	}
	pr, ok := s.produk[produkID]
	if !ok || !s.cabangAda[cabangID] {
		return nil, ErrTidakDitemukan
	}
	s.cabang[[2]int64{cabangID, produkID}] = &p
	return s.tampil(cabangID, pr), nil
}

func (s *storeMemori) tampil(cabangID int64, pr *Produk) *ProdukCabang {
	p := s.cabang[[2]int64{cabangID, pr.ID}]
	ef := pr.HargaJual
	if p.HargaJual != nil {
		ef = *p.HargaJual
	}
	return &ProdukCabang{ProdukID: pr.ID, Barcode: pr.Barcode, Nama: pr.Nama, Satuan: pr.Satuan, Aktif: pr.Aktif,
		StokMinimum: p.StokMinimum, StokRendah: 0 < p.StokMinimum, HargaJualMaster: pr.HargaJual, HargaJualCabang: p.HargaJual, HargaJualEfektif: ef}
}

func (s *storeMemori) DaftarCabang(_ context.Context, cabangID int64, f Filter) ([]ProdukCabang, error) {
	if s.gagal != nil {
		return nil, s.gagal
	}
	s.filter = f
	var out []ProdukCabang
	for id := int64(1); id <= s.urut; id++ {
		pr := s.produk[id]
		if _, ok := s.cabang[[2]int64{cabangID, id}]; !ok || (f.Aktif != nil && pr.Aktif != *f.Aktif) {
			continue
		}
		out = append(out, *s.tampil(cabangID, pr))
	}
	return out, nil
}

// ---------------------------------------------------------------- auth palsu

type storePengguna map[int64]*auth.Pengguna

func (s storePengguna) PenggunaByNama(context.Context, string) (*auth.Pengguna, error) {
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
	pengguna := storePengguna{
		idKasir:      {ID: idKasir, NamaPengguna: "rina.kasir", Peran: auth.PeranKasir, CabangID: ptr(1), Aktif: true},
		idKepalaToko: {ID: idKepalaToko, NamaPengguna: "budi.kepala", Peran: auth.PeranKepalaToko, CabangID: ptr(1), Aktif: true},
		idOwner:      {ID: idOwner, NamaPengguna: "wati.owner", Peran: auth.PeranOwner, Aktif: true},
	}
	l, err := auth.NewLayanan(pengguna, pt, auth.Opsi{Iterasi: 10})
	if err != nil {
		t.Fatal(err)
	}
	st := baruStore()
	mux := http.NewServeMux()
	Daftarkan(mux, l, st)
	e := &env{mux: mux, store: st, token: map[int64]string{}}
	for id := range pengguna {
		e.token[id], _ = pt.Buat(id, time.Hour)
	}
	return e
}

func (e *env) kirim(t *testing.T, id int64, metode, path, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(metode, path, strings.NewReader(body))
	if id != 0 {
		req.Header.Set("Authorization", "Bearer "+e.token[id])
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	var m map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	return rec, m
}

func (e *env) wajib(t *testing.T, id int64, metode, path, body string, want int) map[string]any {
	t.Helper()
	rec, m := e.kirim(t, id, metode, path, body)
	if rec.Code != want {
		t.Fatalf("%s %s (pengguna %d): got %d, want %d; body=%s", metode, path, id, rec.Code, want, rec.Body.String())
	}
	return m
}

const indomie = `{"barcode":"8991002101234","nama":"Indomie Goreng","harga_beli":2800,"harga_jual":3500,"stok_minimum":100}`

// ---------------------------------------------------------------- test

func TestAksesPerPeran(t *testing.T) {
	e := siapkan(t)
	e.wajib(t, idOwner, "POST", "/api/produk", indomie, 201)
	for _, c := range []struct {
		pengguna     int64
		metode, path string
		body         string
		want         int
	}{
		{0, "GET", "/api/produk", "", 401},
		{0, "POST", "/api/produk", indomie, 401},
		{0, "GET", "/api/cabang/1/produk", "", 401},
		{idKasir, "POST", "/api/produk", `{"barcode":"1","nama":"x","harga_jual":1}`, 403},
		{idKepalaToko, "POST", "/api/produk", `{"barcode":"1","nama":"x","harga_jual":1}`, 403},
		{idKasir, "PATCH", "/api/produk/1", `{"harga_jual":1}`, 403},
		{idKepalaToko, "PATCH", "/api/produk/1", `{"harga_jual":1}`, 403},
		{idKasir, "PUT", "/api/cabang/1/produk/1", `{"stok_minimum":5}`, 403},
		{idKepalaToko, "PUT", "/api/cabang/1/produk/1", `{"stok_minimum":5}`, 403},
		{idKasir, "GET", "/api/produk", "", 200},
		{idKasir, "GET", "/api/produk/1", "", 200},
		{idKasir, "GET", "/api/produk/barcode/8991002101234", "", 200},
		{idKepalaToko, "GET", "/api/cabang/1/produk", "", 200},
		{idKasir, "GET", "/api/cabang/1/produk", "", 200},
		{idKasir, "GET", "/api/cabang/2/produk", "", 403}, // cabang lain
		{idKepalaToko, "GET", "/api/cabang/2/produk", "", 403},
		{idOwner, "GET", "/api/cabang/2/produk", "", 200},
	} {
		if rec, _ := e.kirim(t, c.pengguna, c.metode, c.path, c.body); rec.Code != c.want {
			t.Errorf("%s %s (pengguna %d): got %d, want %d", c.metode, c.path, c.pengguna, rec.Code, c.want)
		}
	}
}

func TestHargaBeliHanyaUntukOwner(t *testing.T) {
	e := siapkan(t)
	e.wajib(t, idOwner, "POST", "/api/produk", indomie, 201)
	for _, path := range []string{"/api/produk/1", "/api/produk/barcode/8991002101234"} {
		if m := e.wajib(t, idOwner, "GET", path, "", 200); m["harga_beli"] != float64(2800) {
			t.Errorf("owner %s: harga_beli = %v", path, m["harga_beli"])
		}
		for _, id := range []int64{idKasir, idKepalaToko} {
			rec, m := e.kirim(t, id, "GET", path, "")
			if _, ada := m["harga_beli"]; ada || strings.Contains(rec.Body.String(), "harga_beli") {
				t.Errorf("pengguna %d %s: harga_beli bocor: %s", id, path, rec.Body.String())
			}
			if m["harga_jual"] != float64(3500) {
				t.Errorf("harga_jual = %v", m["harga_jual"])
			}
		}
	}
	rec, _ := e.kirim(t, idKasir, "GET", "/api/produk", "")
	if strings.Contains(rec.Body.String(), "harga_beli") {
		t.Errorf("daftar untuk kasir membocorkan harga_beli: %s", rec.Body.String())
	}
	rec, _ = e.kirim(t, idOwner, "GET", "/api/produk", "")
	if !strings.Contains(rec.Body.String(), `"harga_beli":2800`) {
		t.Errorf("daftar untuk owner harus memuat harga_beli: %s", rec.Body.String())
	}
	// Respons pembuatan/ubah oleh Owner memuat harga_beli; store tidak boleh ikut berubah oleh penyamaran.
	if e.store.produk[1].HargaBeli == nil {
		t.Error("penyamaran harga_beli tidak boleh mengubah data di store")
	}
}

func TestBuatProduk(t *testing.T) {
	e := siapkan(t)
	m := e.wajib(t, idOwner, "POST", "/api/produk", `{"barcode":" 8991002101234 ","nama":" Indomie Goreng ","harga_beli":2800,"harga_jual":3500,"stok_minimum":100}`, 201)
	if m["barcode"] != "8991002101234" || m["nama"] != "Indomie Goreng" || m["satuan"] != "pcs" || m["aktif"] != true {
		t.Errorf("hasil tidak sesuai: %v", m)
	}
	for c := int64(1); c <= 2; c++ {
		if p := e.store.cabang[[2]int64{c, 1}]; p == nil || p.StokMinimum != 100 {
			t.Errorf("cabang %d: stok minimum tidak diterapkan: %+v", c, p)
		}
	}
	e.wajib(t, idOwner, "POST", "/api/produk", `{"barcode":"8991002101234","nama":"Lain","harga_jual":1}`, 409)
}

func TestBuatProdukValidasi(t *testing.T) {
	e := siapkan(t)
	for nama, body := range map[string]string{
		"barcode kosong":       `{"barcode":"","nama":"x","harga_jual":1}`,
		"barcode spasi saja":   `{"barcode":"   ","nama":"x","harga_jual":1}`,
		"barcode berspasi":     `{"barcode":"89 91","nama":"x","harga_jual":1}`,
		"barcode kontrol":      `{"barcode":"89\u000091","nama":"x","harga_jual":1}`,
		"barcode kepanjangan":  `{"barcode":"` + strings.Repeat("1", 51) + `","nama":"x","harga_jual":1}`,
		"nama kosong":          `{"barcode":"1","nama":" ","harga_jual":1}`,
		"nama kepanjangan":     `{"barcode":"1","nama":"` + strings.Repeat("a", 201) + `","harga_jual":1}`,
		"satuan kepanjangan":   `{"barcode":"1","nama":"x","satuan":"` + strings.Repeat("a", 21) + `","harga_jual":1}`,
		"harga jual negatif":   `{"barcode":"1","nama":"x","harga_jual":-1}`,
		"harga beli negatif":   `{"barcode":"1","nama":"x","harga_beli":-1,"harga_jual":1}`,
		"harga terlalu besar":  `{"barcode":"1","nama":"x","harga_jual":1000000001}`,
		"harga meluap int64":   `{"barcode":"1","nama":"x","harga_jual":99999999999999999999}`,
		"harga desimal":        `{"barcode":"1","nama":"x","harga_jual":1.5}`,
		"harga string":         `{"barcode":"1","nama":"x","harga_jual":"1"}`,
		"stok minimum negatif": `{"barcode":"1","nama":"x","harga_jual":1,"stok_minimum":-1}`,
		"stok minimum meluap":  `{"barcode":"1","nama":"x","harga_jual":1,"stok_minimum":2147483648}`,
		"field tak dikenal":    `{"barcode":"1","nama":"x","harga_jual":1,"stok":5}`,
		"bukan JSON":           `bukan json`,
		"body kosong":          ``,
		"dua objek":            `{"barcode":"1","nama":"x","harga_jual":1}{}`,
	} {
		t.Run(nama, func(t *testing.T) {
			e.wajib(t, idOwner, "POST", "/api/produk", body, 400)
		})
	}
	if len(e.store.produk) != 0 {
		t.Errorf("tidak ada produk yang boleh tersimpan, ada %d", len(e.store.produk))
	}
	// Batas atas yang masih sah.
	e.wajib(t, idOwner, "POST", "/api/produk", `{"barcode":"`+strings.Repeat("1", 50)+`","nama":"x","harga_beli":0,"harga_jual":1000000000,"stok_minimum":2147483647}`, 201)
}

func TestBodyTerlaluBesarDitolak(t *testing.T) {
	e := siapkan(t)
	e.wajib(t, idOwner, "POST", "/api/produk", `{"barcode":"1","nama":"`+strings.Repeat("a", 9000)+`","harga_jual":1}`, 400)
}

func TestUbahProduk(t *testing.T) {
	e := siapkan(t)
	e.wajib(t, idOwner, "POST", "/api/produk", indomie, 201)
	e.wajib(t, idOwner, "POST", "/api/produk", `{"barcode":"2","nama":"Teh Botol","harga_jual":5000}`, 201)

	m := e.wajib(t, idOwner, "PATCH", "/api/produk/1", `{"harga_jual":3700,"harga_beli":2900,"nama":"Indomie Goreng Spesial"}`, 200)
	if m["harga_jual"] != float64(3700) || m["harga_beli"] != float64(2900) || m["nama"] != "Indomie Goreng Spesial" || m["barcode"] != "8991002101234" {
		t.Errorf("hasil tidak sesuai: %v", m)
	}
	// Harga 0 sah dan bukan "tidak diubah".
	m = e.wajib(t, idOwner, "PATCH", "/api/produk/1", `{"harga_beli":0}`, 200)
	if m["harga_beli"] != float64(0) || m["harga_jual"] != float64(3700) {
		t.Errorf("harga_beli 0 harus tersimpan: %v", m)
	}
	m = e.wajib(t, idOwner, "PATCH", "/api/produk/1", `{"aktif":false}`, 200)
	if m["aktif"] != false {
		t.Errorf("aktif harus false: %v", m)
	}

	e.wajib(t, idOwner, "PATCH", "/api/produk/1", `{}`, 400)
	e.wajib(t, idOwner, "PATCH", "/api/produk/1", `{"harga_jual":-5}`, 400)
	e.wajib(t, idOwner, "PATCH", "/api/produk/1", `{"nama":""}`, 400)
	e.wajib(t, idOwner, "PATCH", "/api/produk/1", `{"id":9}`, 400)
	e.wajib(t, idOwner, "PATCH", "/api/produk/abc", `{"nama":"x"}`, 400)
	e.wajib(t, idOwner, "PATCH", "/api/produk/0", `{"nama":"x"}`, 400)
	e.wajib(t, idOwner, "PATCH", "/api/produk/99", `{"nama":"x"}`, 404)
	e.wajib(t, idOwner, "PATCH", "/api/produk/1", `{"barcode":"2"}`, 409)
	if e.store.produk[1].HargaJual != 3700 {
		t.Errorf("permintaan ditolak tidak boleh mengubah harga: %d", e.store.produk[1].HargaJual)
	}
}

func TestProdukNonaktifHanyaTerlihatOwner(t *testing.T) {
	e := siapkan(t)
	e.wajib(t, idOwner, "POST", "/api/produk", indomie, 201)
	e.wajib(t, idOwner, "PATCH", "/api/produk/1", `{"aktif":false}`, 200)
	for _, id := range []int64{idKasir, idKepalaToko} {
		e.wajib(t, id, "GET", "/api/produk/1", "", 404)
		e.wajib(t, id, "GET", "/api/produk/barcode/8991002101234", "", 404)
		// ?aktif=false dari non-Owner tetap difilter ke produk aktif.
		e.wajib(t, id, "GET", "/api/produk?aktif=false", "", 200)
		if f := e.store.filter; f.Aktif == nil || !*f.Aktif {
			t.Errorf("pengguna %d: filter aktif harus dipaksa true, got %+v", id, f.Aktif)
		}
	}
	e.wajib(t, idOwner, "GET", "/api/produk/1", "", 200)
	e.wajib(t, idOwner, "GET", "/api/produk/barcode/8991002101234", "", 200)
	e.wajib(t, idOwner, "GET", "/api/produk?aktif=false", "", 200)
	if f := e.store.filter; f.Aktif == nil || *f.Aktif {
		t.Errorf("owner: filter aktif=false harus diteruskan, got %+v", f.Aktif)
	}
	e.wajib(t, idOwner, "GET", "/api/produk", "", 200)
	if e.store.filter.Aktif != nil {
		t.Errorf("owner tanpa ?aktif harus melihat semua")
	}
}

func TestAmbilProdukTidakAda(t *testing.T) {
	e := siapkan(t)
	e.wajib(t, idKasir, "GET", "/api/produk/1", "", 404)
	e.wajib(t, idKasir, "GET", "/api/produk/abc", "", 400)
	e.wajib(t, idKasir, "GET", "/api/produk/barcode/000", "", 404)
	e.wajib(t, idKasir, "GET", "/api/produk/barcode/"+strings.Repeat("1", 51), "", 400)
}

func TestDaftarParameter(t *testing.T) {
	e := siapkan(t)
	e.wajib(t, idOwner, "POST", "/api/produk", indomie, 201)
	m := e.wajib(t, idKasir, "GET", "/api/produk?q=%20indomie%20&limit=10&offset=5", "", 200)
	if f := e.store.filter; f.Q != "indomie" || f.Limit != 10 || f.Offset != 5 {
		t.Errorf("filter = %+v", f)
	}
	if m["limit"] != float64(10) || m["offset"] != float64(5) {
		t.Errorf("paginasi tidak dikembalikan: %v", m)
	}
	e.wajib(t, idKasir, "GET", "/api/produk", "", 200)
	if e.store.filter.Limit != bawaanLimit {
		t.Errorf("limit bawaan = %d", e.store.filter.Limit)
	}
	for _, q := range []string{"limit=0", "limit=201", "limit=abc", "offset=-1", "offset=x", "aktif=mungkin", "stok_rendah=x", "q=" + strings.Repeat("a", 201)} {
		e.wajib(t, idKasir, "GET", "/api/produk?"+q, "", 400)
		e.wajib(t, idKasir, "GET", "/api/cabang/1/produk?"+q, "", 400)
	}
}

func TestPengaturanCabang(t *testing.T) {
	e := siapkan(t)
	e.wajib(t, idOwner, "POST", "/api/produk", indomie, 201)

	m := e.wajib(t, idOwner, "PUT", "/api/cabang/2/produk/1", `{"stok_minimum":25,"harga_jual":3900}`, 200)
	if m["stok_minimum"] != float64(25) || m["harga_jual_cabang"] != float64(3900) || m["harga_jual_efektif"] != float64(3900) || m["harga_jual_master"] != float64(3500) {
		t.Errorf("hasil tidak sesuai: %v", m)
	}
	if _, ada := m["harga_beli"]; ada {
		t.Error("harga_beli tidak boleh ada di pengaturan cabang")
	}
	// PUT mengganti seluruh pengaturan: tanpa harga_jual = kembali ke harga master.
	m = e.wajib(t, idOwner, "PUT", "/api/cabang/2/produk/1", `{"stok_minimum":30,"harga_jual":null}`, 200)
	if m["harga_jual_cabang"] != nil || m["harga_jual_efektif"] != float64(3500) || m["stok_minimum"] != float64(30) {
		t.Errorf("harga cabang harus kembali ke master: %v", m)
	}
	// Cabang 1 tidak terpengaruh.
	if p := e.store.cabang[[2]int64{1, 1}]; p.StokMinimum != 100 || p.HargaJual != nil {
		t.Errorf("cabang 1 berubah: %+v", p)
	}
	e.wajib(t, idOwner, "PUT", "/api/cabang/1/produk/1", `{"stok_minimum":0}`, 200)

	e.wajib(t, idOwner, "PUT", "/api/cabang/1/produk/1", `{}`, 400)
	e.wajib(t, idOwner, "PUT", "/api/cabang/1/produk/1", `{"harga_jual":100}`, 400)
	e.wajib(t, idOwner, "PUT", "/api/cabang/1/produk/1", `{"stok_minimum":-1}`, 400)
	e.wajib(t, idOwner, "PUT", "/api/cabang/1/produk/1", `{"stok_minimum":2147483648}`, 400)
	e.wajib(t, idOwner, "PUT", "/api/cabang/1/produk/1", `{"stok_minimum":1,"harga_jual":-1}`, 400)
	e.wajib(t, idOwner, "PUT", "/api/cabang/1/produk/1", `{"stok_minimum":1,"stok":50}`, 400) // saldo stok tidak bisa diatur dari sini
	e.wajib(t, idOwner, "PUT", "/api/cabang/1/produk/abc", `{"stok_minimum":1}`, 400)
	e.wajib(t, idOwner, "PUT", "/api/cabang/abc/produk/1", `{"stok_minimum":1}`, 400)
	e.wajib(t, idOwner, "PUT", "/api/cabang/1/produk/99", `{"stok_minimum":1}`, 404)
	e.wajib(t, idOwner, "PUT", "/api/cabang/9/produk/1", `{"stok_minimum":1}`, 404)
}

func TestDaftarProdukCabang(t *testing.T) {
	e := siapkan(t)
	e.wajib(t, idOwner, "POST", "/api/produk", indomie, 201)
	e.wajib(t, idOwner, "POST", "/api/produk", `{"barcode":"2","nama":"Teh Botol","harga_jual":5000}`, 201)
	e.wajib(t, idOwner, "PATCH", "/api/produk/2", `{"aktif":false}`, 200)

	count := func(id int64, path string) int {
		m := e.wajib(t, id, "GET", path, "", 200)
		return len(m["produk"].([]any))
	}
	if n := count(idKasir, "/api/cabang/1/produk"); n != 1 {
		t.Errorf("kasir harus melihat 1 produk aktif, dapat %d", n)
	}
	if n := count(idOwner, "/api/cabang/1/produk"); n != 2 {
		t.Errorf("owner harus melihat 2 produk, dapat %d", n)
	}
	e.wajib(t, idOwner, "GET", "/api/cabang/1/produk?stok_rendah=true", "", 200)
	if !e.store.filter.StokRendah {
		t.Error("stok_rendah harus diteruskan ke store")
	}
	// Daftar kosong tetap berupa array JSON, bukan null.
	rec, _ := e.kirim(t, idOwner, "GET", "/api/cabang/2/produk?q=tidak-ada", "")
	if rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	e.store.cabang = map[[2]int64]*Pengaturan{}
	rec, _ = e.kirim(t, idOwner, "GET", "/api/cabang/1/produk", "")
	if !strings.Contains(rec.Body.String(), `"produk":[]`) {
		t.Errorf("daftar kosong harus []: %s", rec.Body.String())
	}
}

func TestErrorStoreTidakDibocorkan(t *testing.T) {
	e := siapkan(t)
	e.store.gagal = errors.New("pq: password=rahasia relation produk")
	for _, c := range []struct{ metode, path, body string }{
		{"POST", "/api/produk", indomie},
		{"PATCH", "/api/produk/1", `{"nama":"x"}`},
		{"GET", "/api/produk", ""},
		{"GET", "/api/produk/1", ""},
		{"GET", "/api/produk/barcode/1", ""},
		{"GET", "/api/cabang/1/produk", ""},
		{"PUT", "/api/cabang/1/produk/1", `{"stok_minimum":1}`},
	} {
		rec, _ := e.kirim(t, idOwner, c.metode, c.path, c.body)
		if rec.Code != 500 || strings.Contains(rec.Body.String(), "rahasia") {
			t.Errorf("%s %s: got %d %s", c.metode, c.path, rec.Code, rec.Body.String())
		}
	}
}

func TestEscapeLikeDanKondisi(t *testing.T) {
	if got := escapeLike.Replace(`50%_a\b`); got != `50\%\_a\\b` {
		t.Errorf("escapeLike = %q", got)
	}
	aktif := true
	where, args := kondisi(Filter{Q: "50%", Aktif: &aktif}, []string{"TRUE"}, nil)
	if len(where) != 3 || len(args) != 3 {
		t.Fatalf("where=%v args=%v", where, args)
	}
	if args[0] != "50%" || args[1] != `%50\%%` || args[2] != true {
		t.Errorf("args = %v", args)
	}
	for i, w := range where[1:] {
		if !strings.Contains(w, "$") {
			t.Errorf("kondisi %d tidak memakai placeholder: %s", i, w)
		}
	}
	if want := `(p.barcode = $1 OR p.nama ILIKE $2 ESCAPE '\')`; where[1] != want {
		t.Errorf("where[1] = %s, want %s", where[1], want)
	}
	if where[2] != "p.aktif = $"+strconv.Itoa(3) {
		t.Errorf("where[2] = %s", where[2])
	}
	// Masukan pengguna tidak boleh masuk ke teks SQL.
	where, _ = kondisi(Filter{Q: "'; DROP TABLE produk; --"}, []string{"TRUE"}, nil)
	if strings.Contains(strings.Join(where, " "), "DROP") {
		t.Errorf("q masuk ke teks SQL: %v", where)
	}
}
