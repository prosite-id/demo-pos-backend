package pembatalan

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

type trx struct {
	Cabang int64
	Nomor  string
	Status string
	Total  int64
	Item   []StokKembali // produk_id + qty
}

type mutasi struct {
	CabangID, ProdukID, TransaksiID, DibuatOleh int64
	Qty, StokSetelah                            int
}

// storeMemori meniru kontrak StoreSQL dan memakai aturan murni yang sama (PeriksaPengajuan/PeriksaPutusan).
type storeMemori struct {
	trx        map[int64]*trx
	stok       map[[2]int64]int
	permintaan []*Permintaan
	mutasi     []mutasi
	panggilan  int
	gagal      error
}

func (s *storeMemori) Ajukan(_ context.Context, p Pengajuan) (*Permintaan, error) {
	s.panggilan++
	if s.gagal != nil {
		return nil, s.gagal
	}
	t, ok := s.trx[p.TransaksiID]
	if !ok || t.Cabang != p.CabangID {
		return nil, ErrTransaksiTidakAda
	}
	ada := false
	for _, q := range s.permintaan {
		ada = ada || (q.TransaksiID == p.TransaksiID && q.Status == StatusMenunggu)
	}
	if err := PeriksaPengajuan(t.Status, ada); err != nil {
		return nil, err
	}
	q := &Permintaan{ID: int64(len(s.permintaan) + 1), TransaksiID: p.TransaksiID, NomorTransaksi: t.Nomor, Jenis: p.Jenis,
		Nominal: t.Total, Alasan: p.Alasan, Status: StatusMenunggu, DimintaOleh: p.PemintaID, DimintaPada: p.Waktu}
	s.permintaan = append(s.permintaan, q)
	c := *q
	return &c, nil
}

func (s *storeMemori) Putuskan(_ context.Context, p Putusan) (*Permintaan, error) {
	s.panggilan++
	if s.gagal != nil {
		return nil, s.gagal
	}
	if p.PermintaanID < 1 || p.PermintaanID > int64(len(s.permintaan)) {
		return nil, ErrPermintaanTidakAda
	}
	q := s.permintaan[p.PermintaanID-1]
	t := s.trx[q.TransaksiID]
	if t.Cabang != p.CabangID {
		return nil, ErrPermintaanTidakAda
	}
	if err := PeriksaPutusan(q.Status, q.DimintaOleh, p.PenyetujuID, p.Setujui, t.Status); err != nil {
		return nil, err
	}
	q.Status = StatusDitolak
	if p.Setujui {
		q.Status = StatusDisetujui
		t.Status = q.Jenis
		pen := &Penyesuaian{StatusTransaksi: q.Jenis, OmzetDikurangi: q.Nominal}
		for _, it := range t.Item {
			k := [2]int64{p.CabangID, it.ProdukID}
			s.stok[k] += it.Qty
			s.mutasi = append(s.mutasi, mutasi{p.CabangID, it.ProdukID, q.TransaksiID, p.PenyetujuID, it.Qty, s.stok[k]})
			pen.Stok = append(pen.Stok, StokKembali{it.ProdukID, it.Qty, s.stok[k]})
		}
		q.Penyesuaian = pen
	}
	oleh, waktu := p.PenyetujuID, p.Waktu
	q.DiputuskanOleh, q.DiputuskanPada, q.CatatanKeputusan = &oleh, &waktu, p.Catatan
	c := *q
	return &c, nil
}

func (s *storeMemori) Daftar(_ context.Context, cabangID int64, status string) ([]Permintaan, error) {
	s.panggilan++
	var out []Permintaan
	for i := len(s.permintaan) - 1; i >= 0; i-- {
		q := s.permintaan[i]
		if s.trx[q.TransaksiID].Cabang == cabangID && (status == "" || q.Status == status) {
			out = append(out, *q)
		}
	}
	return out, nil
}

// ---------------------------------------------------------------- auth palsu

type storePengguna struct {
	id   map[int64]*auth.Pengguna
	nama map[string]*auth.Pengguna
}

func (s storePengguna) PenggunaByNama(_ context.Context, nama string) (*auth.Pengguna, error) {
	if u, ok := s.nama[nama]; ok {
		c := *u
		return &c, nil
	}
	return nil, auth.ErrTidakDitemukan
}

func (s storePengguna) PenggunaByID(_ context.Context, id int64) (*auth.Pengguna, error) {
	if u, ok := s.id[id]; ok {
		c := *u
		return &c, nil
	}
	return nil, auth.ErrTidakDitemukan
}

func ptr(n int64) *int64 { return &n }

const (
	idKasir        = 1
	idKepalaToko   = 2
	idOwner        = 3
	idKasirLain    = 4 // kasir cabang 2
	idKepalaLain   = 5 // kepala toko cabang 2
	idKasirDua     = 6 // kasir kedua cabang 1
	pinBenar       = "246810"
	pathAjukan     = "/api/cabang/1/transaksi/1/pembatalan"
	pathDaftar     = "/api/cabang/1/pembatalan"
	pathPutusan1   = "/api/cabang/1/pembatalan/1/putusan"
	setujuiBudi    = `{"keputusan":"setujui","nama_supervisor":"budi.kepala","pin":"` + pinBenar + `"}`
	ajukanVoid     = `{"jenis":"void","alasan":"salah scan barang"}`
	ajukanRefund   = `{"jenis":"refund","alasan":"barang rusak"}`
	setujuiSendiri = `{"keputusan":"setujui"}`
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
	ps := storePengguna{id: map[int64]*auth.Pengguna{}, nama: map[string]*auth.Pengguna{}}
	l, err := auth.NewLayanan(ps, pt, auth.Opsi{Iterasi: 10})
	if err != nil {
		t.Fatal(err)
	}
	pin, err := l.HashSandi(pinBenar)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []*auth.Pengguna{
		{ID: idKasir, NamaPengguna: "rina.kasir", Peran: auth.PeranKasir, CabangID: ptr(1), Aktif: true},
		{ID: idKepalaToko, NamaPengguna: "budi.kepala", Peran: auth.PeranKepalaToko, CabangID: ptr(1), Aktif: true, PinHash: pin},
		{ID: idOwner, NamaPengguna: "wati.owner", Peran: auth.PeranOwner, Aktif: true, PinHash: pin},
		{ID: idKasirLain, NamaPengguna: "dewi.kasir", Peran: auth.PeranKasir, CabangID: ptr(2), Aktif: true},
		{ID: idKepalaLain, NamaPengguna: "joko.kepala", Peran: auth.PeranKepalaToko, CabangID: ptr(2), Aktif: true, PinHash: pin},
		{ID: idKasirDua, NamaPengguna: "sari.kasir", Peran: auth.PeranKasir, CabangID: ptr(1), Aktif: true},
	} {
		ps.id[u.ID], ps.nama[u.NamaPengguna] = u, u
	}
	st := &storeMemori{
		trx: map[int64]*trx{
			1: {Cabang: 1, Nomor: "TRX-TU-250512-0001", Status: "selesai", Total: 12000, Item: []StokKembali{{ProdukID: 1, Qty: 2}, {ProdukID: 2, Qty: 1}}},
			2: {Cabang: 1, Nomor: "TRX-TU-250512-0002", Status: "void", Total: 5000, Item: []StokKembali{{ProdukID: 2, Qty: 1}}},
			3: {Cabang: 2, Nomor: "TRX-TB-250512-0001", Status: "selesai", Total: 3500, Item: []StokKembali{{ProdukID: 1, Qty: 1}}},
		},
		stok: map[[2]int64]int{{1, 1}: 98, {1, 2}: 4, {2, 1}: 50},
	}
	mux := http.NewServeMux()
	Daftarkan(mux, l, st)
	e := &env{mux: mux, store: st, token: map[int64]string{}}
	for id := range ps.id {
		e.token[id], _ = pt.Buat(id, time.Hour)
	}
	return e
}

func (e *env) kirim(id int64, metode, path, body string) (*httptest.ResponseRecorder, map[string]any) {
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
	rec, m := e.kirim(id, metode, path, body)
	if rec.Code != want {
		t.Fatalf("%s %s (pengguna %d): got %d, want %d; body=%s", metode, path, id, rec.Code, want, rec.Body.String())
	}
	return m
}

// ---------------------------------------------------------------- test

func TestAksesPerPeran(t *testing.T) {
	for _, c := range []struct {
		nama     string
		pengguna int64
		metode   string
		path     string
		body     string
		want     int
	}{
		{"ajukan tanpa login", 0, "POST", pathAjukan, ajukanVoid, 401},
		{"kepala toko tidak mengajukan", idKepalaToko, "POST", pathAjukan, ajukanVoid, 403},
		{"owner tidak mengajukan", idOwner, "POST", pathAjukan, ajukanVoid, 403},
		{"kasir cabang lain", idKasirLain, "POST", pathAjukan, ajukanVoid, 403},
		{"cabang bukan angka", idKasir, "POST", "/api/cabang/x/transaksi/1/pembatalan", ajukanVoid, 400},
		{"transaksi bukan angka", idKasir, "POST", "/api/cabang/1/transaksi/x/pembatalan", ajukanVoid, 400},
		{"kasir sendiri", idKasir, "POST", pathAjukan, ajukanVoid, 201},

		{"daftar tanpa login", 0, "GET", pathDaftar, "", 401},
		{"kasir tidak melihat daftar", idKasir, "GET", pathDaftar, "", 403},
		{"kepala cabang lain", idKepalaLain, "GET", pathDaftar, "", 403},
		{"kepala toko melihat daftar", idKepalaToko, "GET", pathDaftar, "", 200},
		{"owner melihat daftar", idOwner, "GET", pathDaftar, "", 200},

		{"putusan tanpa login", 0, "POST", pathPutusan1, setujuiSendiri, 401},
		{"kasir cabang lain memutuskan", idKasirLain, "POST", pathPutusan1, setujuiBudi, 403},
		{"kepala cabang lain memutuskan", idKepalaLain, "POST", pathPutusan1, setujuiSendiri, 403},
		{"cabang putusan bukan angka", idKepalaToko, "POST", "/api/cabang/x/pembatalan/1/putusan", setujuiSendiri, 400},
		{"permintaan bukan angka", idKepalaToko, "POST", "/api/cabang/1/pembatalan/x/putusan", setujuiSendiri, 400},
	} {
		t.Run(c.nama, func(t *testing.T) {
			e := siapkan(t)
			before := e.store.panggilan
			e.wajib(t, c.pengguna, c.metode, c.path, c.body, c.want)
			if c.want != 200 && c.want != 201 && e.store.panggilan != before {
				t.Errorf("store tidak boleh dipanggil untuk permintaan yang ditolak")
			}
		})
	}
}

func TestAjukanLaluSetujuiDenganPIN(t *testing.T) {
	e := siapkan(t)
	m := e.wajib(t, idKasir, "POST", pathAjukan, ajukanRefund, 201)
	if m["status"] != "menunggu" || m["jenis"] != "refund" || m["nominal"] != 12000.0 || m["diminta_oleh"] != float64(idKasir) {
		t.Fatalf("permintaan: %v", m)
	}
	// Belum diputuskan: stok dan status transaksi tidak berubah.
	if e.store.trx[1].Status != "selesai" || e.store.stok[[2]int64{1, 1}] != 98 {
		t.Fatalf("pengajuan tidak boleh mengubah transaksi/stok")
	}

	m = e.wajib(t, idKasir, "POST", pathPutusan1, `{"keputusan":"setujui","catatan":" ok ","nama_supervisor":"budi.kepala","pin":"`+pinBenar+`"}`, 200)
	if m["status"] != "disetujui" || m["diputuskan_oleh"] != float64(idKepalaToko) || m["catatan_keputusan"] != "ok" {
		t.Errorf("penyetuju harus tercatat: %v", m)
	}
	pen := m["penyesuaian"].(map[string]any)
	if pen["status_transaksi"] != "refund" || pen["omzet_dikurangi"] != 12000.0 || len(pen["stok"].([]any)) != 2 {
		t.Errorf("penyesuaian: %v", pen)
	}
	if e.store.trx[1].Status != "refund" {
		t.Errorf("status transaksi = %q", e.store.trx[1].Status)
	}
	if e.store.stok[[2]int64{1, 1}] != 100 || e.store.stok[[2]int64{1, 2}] != 5 {
		t.Errorf("stok = %v, want 100 dan 5", e.store.stok)
	}
	if len(e.store.mutasi) != 2 || e.store.mutasi[0].Qty != 2 || e.store.mutasi[0].StokSetelah != 100 || e.store.mutasi[0].DibuatOleh != idKepalaToko {
		t.Errorf("mutasi = %+v", e.store.mutasi)
	}
	if e.store.stok[[2]int64{2, 1}] != 50 {
		t.Errorf("stok cabang lain tidak boleh berubah")
	}
}

func TestSetujuiDenganAkunSupervisor(t *testing.T) {
	for _, pengguna := range []int64{idKepalaToko, idOwner} {
		e := siapkan(t)
		e.wajib(t, idKasir, "POST", pathAjukan, ajukanVoid, 201)
		m := e.wajib(t, pengguna, "POST", pathPutusan1, setujuiSendiri, 200)
		if m["status"] != "disetujui" || m["diputuskan_oleh"] != float64(pengguna) {
			t.Errorf("pengguna %d: %v", pengguna, m)
		}
		if e.store.trx[1].Status != "void" || e.store.stok[[2]int64{1, 1}] != 100 {
			t.Errorf("pengguna %d: transaksi/stok tidak disesuaikan", pengguna)
		}
	}
}

func TestTolakTidakMengubahStokDanBisaDiajukanUlang(t *testing.T) {
	e := siapkan(t)
	e.wajib(t, idKasir, "POST", pathAjukan, ajukanVoid, 201)
	m := e.wajib(t, idKepalaToko, "POST", pathPutusan1, `{"keputusan":"tolak","catatan":"barang masih dipakai"}`, 200)
	if m["status"] != "ditolak" || m["diputuskan_oleh"] != float64(idKepalaToko) || m["penyesuaian"] != nil {
		t.Errorf("tolak: %v", m)
	}
	if e.store.trx[1].Status != "selesai" || e.store.stok[[2]int64{1, 1}] != 98 || len(e.store.mutasi) != 0 {
		t.Errorf("penolakan tidak boleh mengubah transaksi/stok")
	}
	e.wajib(t, idKepalaToko, "POST", pathPutusan1, setujuiSendiri, 409) // sudah diputuskan
	e.wajib(t, idKasir, "POST", pathAjukan, ajukanVoid, 201)            // boleh diajukan lagi
}

func TestTidakBisaDiputuskanDuaKali(t *testing.T) {
	e := siapkan(t)
	e.wajib(t, idKasir, "POST", pathAjukan, ajukanVoid, 201)
	e.wajib(t, idKepalaToko, "POST", pathPutusan1, setujuiSendiri, 200)
	e.wajib(t, idKepalaToko, "POST", pathPutusan1, setujuiSendiri, 409)
	e.wajib(t, idKasir, "POST", pathPutusan1, setujuiBudi, 409)
	e.wajib(t, idKasir, "POST", pathAjukan, ajukanVoid, 409) // transaksi sudah void
	if e.store.stok[[2]int64{1, 1}] != 100 || len(e.store.mutasi) != 2 {
		t.Errorf("stok tidak boleh dikembalikan dua kali: %v %+v", e.store.stok, e.store.mutasi)
	}
}

func TestAjukanDitolakBilaTidakLayak(t *testing.T) {
	e := siapkan(t)
	e.wajib(t, idKasir, "POST", "/api/cabang/1/transaksi/2/pembatalan", ajukanVoid, 409)  // sudah void
	e.wajib(t, idKasir, "POST", "/api/cabang/1/transaksi/99/pembatalan", ajukanVoid, 404) // tidak ada
	e.wajib(t, idKasir, "POST", "/api/cabang/1/transaksi/3/pembatalan", ajukanVoid, 404)  // milik cabang 2
	e.wajib(t, idKasir, "POST", pathAjukan, ajukanVoid, 201)
	e.wajib(t, idKasirDua, "POST", pathAjukan, ajukanRefund, 409) // sudah ada yang menunggu
}

func TestPutusanPermintaanCabangLain(t *testing.T) {
	e := siapkan(t)
	e.wajib(t, idKasirLain, "POST", "/api/cabang/2/transaksi/3/pembatalan", ajukanVoid, 201)
	// Kepala Toko cabang 1 tidak boleh menyentuh permintaan cabang 2 lewat path cabangnya.
	e.wajib(t, idKepalaToko, "POST", pathPutusan1, setujuiSendiri, 404)
	if e.store.trx[3].Status != "selesai" {
		t.Errorf("transaksi cabang lain berubah")
	}
}

func TestPINSupervisorDitolak(t *testing.T) {
	for nama, c := range map[string]struct {
		pengguna int64
		body     string
		want     int
	}{
		"pin salah":               {idKasir, `{"keputusan":"setujui","nama_supervisor":"budi.kepala","pin":"000000"}`, 403},
		"supervisor tak ada":      {idKasir, `{"keputusan":"setujui","nama_supervisor":"hantu.toko","pin":"` + pinBenar + `"}`, 403},
		"kepala cabang lain":      {idKasir, `{"keputusan":"setujui","nama_supervisor":"joko.kepala","pin":"` + pinBenar + `"}`, 403},
		"kasir sebagai penyetuju": {idKasir, `{"keputusan":"setujui","nama_supervisor":"sari.kasir","pin":"` + pinBenar + `"}`, 403},
		"tanpa pin":               {idKasir, `{"keputusan":"setujui","nama_supervisor":"budi.kepala"}`, 400},
		"tanpa nama":              {idKasir, `{"keputusan":"setujui","pin":"` + pinBenar + `"}`, 400},
		"pin terlalu panjang":     {idKasir, `{"keputusan":"setujui","nama_supervisor":"budi.kepala","pin":"` + strings.Repeat("9", 65) + `"}`, 400},
		"supervisor kirim pin":    {idKepalaToko, setujuiBudi, 400},
	} {
		t.Run(nama, func(t *testing.T) {
			e := siapkan(t)
			e.wajib(t, idKasir, "POST", pathAjukan, ajukanVoid, 201)
			before := e.store.panggilan
			e.wajib(t, c.pengguna, "POST", pathPutusan1, c.body, c.want)
			if e.store.panggilan != before || e.store.trx[1].Status != "selesai" || e.store.stok[[2]int64{1, 1}] != 98 {
				t.Errorf("persetujuan yang gagal tidak boleh menyentuh store/stok")
			}
		})
	}
}

func TestPINSalahBerulangDikunci(t *testing.T) {
	e := siapkan(t)
	e.wajib(t, idKasir, "POST", pathAjukan, ajukanVoid, 201)
	salah := `{"keputusan":"setujui","nama_supervisor":"budi.kepala","pin":"000000"}`
	for i := 0; i < 5; i++ {
		e.wajib(t, idKasir, "POST", pathPutusan1, salah, 403)
	}
	rec, _ := e.kirim(idKasir, "POST", pathPutusan1, setujuiBudi) // PIN benar pun ditolak saat terkunci
	if rec.Code != 429 || rec.Header().Get("Retry-After") == "" {
		t.Errorf("got %d Retry-After=%q, want 429 dengan Retry-After", rec.Code, rec.Header().Get("Retry-After"))
	}
	if e.store.trx[1].Status != "selesai" {
		t.Errorf("transaksi berubah walau PIN terkunci")
	}
}

func TestKasirTidakBisaMenyetujuiTanpaSupervisorLainDariDirinya(t *testing.T) {
	e := siapkan(t)
	e.wajib(t, idKasir, "POST", pathAjukan, ajukanVoid, 201)
	// Kasir yang mengajukan memakai namanya sendiri sebagai "supervisor".
	e.wajib(t, idKasir, "POST", pathPutusan1, `{"keputusan":"setujui","nama_supervisor":"rina.kasir","pin":"`+pinBenar+`"}`, 403)
}

func TestValidasiMasukan(t *testing.T) {
	e := siapkan(t)
	for nama, body := range map[string]string{
		"bukan json":        `bukan json`,
		"dua objek":         ajukanVoid + `{}`,
		"field tak dikenal": `{"jenis":"void","alasan":"x","nominal":1}`,
		"jenis kosong":      `{"alasan":"x"}`,
		"jenis asing":       `{"jenis":"hapus","alasan":"x"}`,
		"alasan kosong":     `{"jenis":"void"}`,
		"alasan spasi":      `{"jenis":"void","alasan":"   "}`,
		"alasan panjang":    `{"jenis":"void","alasan":"` + strings.Repeat("a", 501) + `"}`,
		"alasan kontrol":    `{"jenis":"void","alasan":"a\u0000b"}`,
	} {
		t.Run("ajukan "+nama, func(t *testing.T) {
			e.wajib(t, idKasir, "POST", pathAjukan, body, 400)
		})
	}
	e.wajib(t, idKasir, "POST", pathAjukan, ajukanVoid, 201)
	for nama, body := range map[string]string{
		"keputusan kosong":  `{}`,
		"keputusan asing":   `{"keputusan":"mungkin"}`,
		"catatan panjang":   `{"keputusan":"tolak","catatan":"` + strings.Repeat("a", 501) + `"}`,
		"catatan kontrol":   `{"keputusan":"tolak","catatan":"a\u0007b"}`,
		"field tak dikenal": `{"keputusan":"tolak","penyetuju_id":9}`,
	} {
		t.Run("putusan "+nama, func(t *testing.T) {
			e.wajib(t, idKepalaToko, "POST", pathPutusan1, body, 400)
		})
	}
	if e.store.panggilan != 1 {
		t.Errorf("masukan tidak valid tidak boleh sampai ke store (panggilan=%d)", e.store.panggilan)
	}
}

func TestDaftar(t *testing.T) {
	e := siapkan(t)
	e.wajib(t, idKasir, "POST", pathAjukan, ajukanVoid, 201)
	e.wajib(t, idKepalaToko, "POST", pathPutusan1, `{"keputusan":"tolak"}`, 200)
	e.wajib(t, idKasir, "POST", pathAjukan, ajukanRefund, 201)
	e.wajib(t, idKasirLain, "POST", "/api/cabang/2/transaksi/3/pembatalan", ajukanVoid, 201)

	jumlah := func(query string) int {
		rec, _ := e.kirim(idKepalaToko, "GET", pathDaftar+query, "")
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", query, rec.Code, rec.Body.String())
		}
		var out []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return len(out)
	}
	if n := jumlah(""); n != 1 {
		t.Errorf("bawaan hanya menunggu cabang 1: %d", n)
	}
	if n := jumlah("?status=semua"); n != 2 {
		t.Errorf("semua cabang 1: %d", n)
	}
	if n := jumlah("?status=ditolak"); n != 1 {
		t.Errorf("ditolak: %d", n)
	}
	if n := jumlah("?status=disetujui"); n != 0 {
		t.Errorf("disetujui: %d", n)
	}
	e.wajib(t, idKepalaToko, "GET", pathDaftar+"?status=apa", "", 400)
	rec, _ := e.kirim(idKepalaToko, "GET", pathDaftar+"?status=disetujui", "")
	if strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Errorf("daftar kosong harus [] bukan null: %q", rec.Body.String())
	}
}

func TestResponsTanpaHargaBeli(t *testing.T) {
	e := siapkan(t)
	rec, _ := e.kirim(idKasir, "POST", pathAjukan, ajukanVoid)
	rec2, _ := e.kirim(idKepalaToko, "POST", pathPutusan1, setujuiSendiri)
	if strings.Contains(rec.Body.String()+rec2.Body.String(), "harga_beli") {
		t.Errorf("harga beli (HPP) bocor")
	}
}

func TestErrorStoreDipetakan(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
	}{
		{ErrTransaksiTidakAda, 404},
		{ErrPermintaanTidakAda, 404},
		{ErrTransaksiBukanSelesai, 409},
		{ErrSudahAdaPermintaan, 409},
		{ErrSudahDiputuskan, 409},
		{ErrPenyetujuPeminta, 403},
		{errors.New("pq: koneksi putus ke 10.0.0.5"), 500},
	} {
		e := siapkan(t)
		e.store.gagal = c.err
		for _, r := range []struct {
			pengguna   int64
			path, body string
		}{{idKasir, pathAjukan, ajukanVoid}, {idKepalaToko, pathPutusan1, setujuiSendiri}} {
			rec, m := e.kirim(r.pengguna, "POST", r.path, r.body)
			if rec.Code != c.want {
				t.Errorf("%v di %s: got %d, want %d", c.err, r.path, rec.Code, c.want)
			}
			if c.want == 500 && strings.Contains(m["error"].(string), "10.0.0.5") {
				t.Errorf("detail error internal bocor: %v", m)
			}
		}
	}
}

func TestPeriksaPengajuan(t *testing.T) {
	for nama, c := range map[string]struct {
		status string
		ada    bool
		err    error
	}{
		"selesai":        {"selesai", false, nil},
		"ditahan":        {"ditahan", false, ErrTransaksiBukanSelesai},
		"void":           {"void", false, ErrTransaksiBukanSelesai},
		"refund":         {"refund", false, ErrTransaksiBukanSelesai},
		"sudah menunggu": {"selesai", true, ErrSudahAdaPermintaan},
	} {
		t.Run(nama, func(t *testing.T) {
			if err := PeriksaPengajuan(c.status, c.ada); !errors.Is(err, c.err) {
				t.Errorf("err = %v, want %v", err, c.err)
			}
		})
	}
}

func TestPeriksaPutusan(t *testing.T) {
	for nama, c := range map[string]struct {
		statusPermintaan string
		peminta, setuju  int64
		setujui          bool
		statusTrx        string
		err              error
	}{
		"setuju":                     {StatusMenunggu, 1, 2, true, "selesai", nil},
		"tolak":                      {StatusMenunggu, 1, 2, false, "selesai", nil},
		"tolak walau transaksi lain": {StatusMenunggu, 1, 2, false, "void", nil},
		"sudah disetujui":            {StatusDisetujui, 1, 2, true, "void", ErrSudahDiputuskan},
		"sudah ditolak":              {StatusDitolak, 1, 2, false, "selesai", ErrSudahDiputuskan},
		"peminta sendiri":            {StatusMenunggu, 1, 1, true, "selesai", ErrPenyetujuPeminta},
		"transaksi sudah void":       {StatusMenunggu, 1, 2, true, "void", ErrTransaksiBukanSelesai},
	} {
		t.Run(nama, func(t *testing.T) {
			if err := PeriksaPutusan(c.statusPermintaan, c.peminta, c.setuju, c.setujui, c.statusTrx); !errors.Is(err, c.err) {
				t.Errorf("err = %v, want %v", err, c.err)
			}
		})
	}
}
