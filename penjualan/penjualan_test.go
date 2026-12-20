package penjualan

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

type mutasi struct {
	CabangID, ProdukID int64
	Qty, StokSetelah   int
	TransaksiID        int64
}

// storeMemori meniru kontrak StoreSQL: semua pemeriksaan dilakukan sebelum stok disentuh,
// sehingga penjualan yang gagal tidak mengubah apa pun.
type storeMemori struct {
	shiftTerbuka map[[2]int64]int64 // (cabang, kasir) -> shift
	produk       map[[2]int64]*BarisStok
	mutasi       []mutasi
	transaksi    []*Transaksi
	diterima     []Penjualan
	gagal        error
}

func (s *storeMemori) Jual(_ context.Context, j Penjualan) (*Transaksi, error) {
	s.diterima = append(s.diterima, j)
	if s.gagal != nil {
		return nil, s.gagal
	}
	shift, ok := s.shiftTerbuka[[2]int64{j.CabangID, j.KasirID}]
	if !ok {
		return nil, ErrShiftTutup
	}
	t := &Transaksi{ID: int64(len(s.transaksi) + 1), Nomor: NomorTransaksi("TU", j.Waktu, len(s.transaksi)+1), CabangID: j.CabangID,
		ShiftID: shift, KasirID: j.KasirID, Status: "selesai", UkuranStruk: j.UkuranStruk, DibayarPada: j.Waktu}
	for _, m := range j.Item {
		b, ok := s.produk[[2]int64{j.CabangID, m.ProdukID}]
		if !ok {
			return nil, ErrProdukTidakAda
		}
		it, err := SusunItem(m, *b)
		if err != nil {
			return nil, err
		}
		t.Item = append(t.Item, it)
		t.Subtotal += it.Subtotal
	}
	t.Total = t.Subtotal
	var err error
	if t.Pembayaran, err = AlokasiBayar(t.Total, j.Bayar); err != nil {
		return nil, err
	}
	for _, p := range t.Pembayaran {
		t.Kembalian += p.Kembalian
	}
	for _, it := range t.Item {
		b := s.produk[[2]int64{j.CabangID, it.ProdukID}]
		b.Stok -= it.Qty
		s.mutasi = append(s.mutasi, mutasi{j.CabangID, it.ProdukID, -it.Qty, b.Stok, t.ID})
	}
	s.transaksi = append(s.transaksi, t)
	return t, nil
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
	idKasirLain  = 4 // kasir cabang 2
	idKasirTanpa = 5 // kasir cabang 1 tanpa shift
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
		idKasirLain:  {ID: idKasirLain, NamaPengguna: "dewi.kasir", Peran: auth.PeranKasir, CabangID: ptr(2), Aktif: true},
		idKasirTanpa: {ID: idKasirTanpa, NamaPengguna: "tono.kasir", Peran: auth.PeranKasir, CabangID: ptr(1), Aktif: true},
	}
	l, err := auth.NewLayanan(pengguna, pt, auth.Opsi{Iterasi: 10})
	if err != nil {
		t.Fatal(err)
	}
	st := &storeMemori{
		shiftTerbuka: map[[2]int64]int64{{1, idKasir}: 10, {2, idKasirLain}: 20},
		produk: map[[2]int64]*BarisStok{
			{1, 1}: {ProdukID: 1, Barcode: "8991002101234", Nama: "Indomie Goreng", Aktif: true, Stok: 100, HargaJual: 3500, HargaBeli: 2800},
			{1, 2}: {ProdukID: 2, Barcode: "8992222000011", Nama: "Teh Botol", Aktif: true, Stok: 5, HargaJual: 5000, HargaBeli: 3900},
			{1, 3}: {ProdukID: 3, Barcode: "8993333000022", Nama: "Produk Lama", Aktif: false, Stok: 10, HargaJual: 1000},
		},
	}
	mux := http.NewServeMux()
	Daftarkan(mux, l, st)
	e := &env{mux: mux, store: st, token: map[int64]string{}}
	for id := range pengguna {
		e.token[id], _ = pt.Buat(id, time.Hour)
	}
	return e
}

func (e *env) kirim(id int64, path, body string) (*httptest.ResponseRecorder, map[string]any) {
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	if id != 0 {
		req.Header.Set("Authorization", "Bearer "+e.token[id])
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	var m map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	return rec, m
}

func (e *env) wajib(t *testing.T, id int64, path, body string, want int) map[string]any {
	t.Helper()
	rec, m := e.kirim(id, path, body)
	if rec.Code != want {
		t.Fatalf("POST %s (pengguna %d): got %d, want %d; body=%s", path, id, rec.Code, want, rec.Body.String())
	}
	return m
}

const (
	pathJual = "/api/cabang/1/transaksi"
	jualPas  = `{"item":[{"produk_id":1,"qty":2},{"produk_id":2,"qty":1}],"pembayaran":[{"metode":"tunai","nominal":12000}]}` // total 12000
)

// ---------------------------------------------------------------- test

func TestAksesPerPeran(t *testing.T) {
	e := siapkan(t)
	for _, c := range []struct {
		pengguna int64
		path     string
		want     int
	}{
		{0, pathJual, 401},
		{idKepalaToko, pathJual, 403}, // Kepala Toko tidak menjual
		{idOwner, pathJual, 403},      // Owner tidak menjual
		{idKasirLain, pathJual, 403},  // cabang lain
		{idKasir, "/api/cabang/2/transaksi", 403},
		{idKasir, "/api/cabang/x/transaksi", 400},
		{idKasir, pathJual, 201},
	} {
		e.wajib(t, c.pengguna, c.path, jualPas, c.want)
	}
	if n := len(e.store.diterima); n != 1 {
		t.Errorf("store hanya boleh dipanggil untuk permintaan sah, dipanggil %d kali", n)
	}
}

func TestJualMengurangiStokDanMencatatMutasi(t *testing.T) {
	e := siapkan(t)
	m := e.wajib(t, idKasir, pathJual, jualPas, 201)
	if m["status"] != "selesai" || m["total"] != 12000.0 || m["subtotal"] != 12000.0 || m["kembalian"] != 0.0 {
		t.Errorf("transaksi tidak sesuai: %v", m)
	}
	if !strings.HasPrefix(m["nomor"].(string), "TRX-") {
		t.Errorf("nomor = %v", m["nomor"])
	}
	if got := e.store.produk[[2]int64{1, 1}].Stok; got != 98 {
		t.Errorf("stok produk 1 = %d, want 98", got)
	}
	if got := e.store.produk[[2]int64{1, 2}].Stok; got != 4 {
		t.Errorf("stok produk 2 = %d, want 4", got)
	}
	if len(e.store.mutasi) != 2 || e.store.mutasi[0].Qty != -2 || e.store.mutasi[0].StokSetelah != 98 || e.store.mutasi[1].StokSetelah != 4 {
		t.Errorf("mutasi = %+v", e.store.mutasi)
	}
	j := e.store.diterima[0]
	if j.KasirID != idKasir || j.CabangID != 1 || j.UkuranStruk != "80mm" {
		t.Errorf("penjualan diteruskan = %+v", j)
	}
}

func TestResponsTanpaHargaBeli(t *testing.T) {
	e := siapkan(t)
	rec, _ := e.kirim(idKasir, pathJual, jualPas)
	if rec.Code != 201 {
		t.Fatal(rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "harga_beli") || strings.Contains(rec.Body.String(), "2800") {
		t.Errorf("harga beli (HPP) bocor ke kasir: %s", rec.Body.String())
	}
}

func TestKembalianTunaiDanEDC(t *testing.T) {
	e := siapkan(t)
	m := e.wajib(t, idKasir, pathJual,
		`{"item":[{"produk_id":1,"qty":2}],"ukuran_struk":"58mm","pembayaran":[{"metode":"tunai","nominal":10000}]}`, 201)
	if m["total"] != 7000.0 || m["kembalian"] != 3000.0 || m["ukuran_struk"] != "58mm" {
		t.Errorf("tunai: %v", m)
	}
	m = e.wajib(t, idKasir, pathJual,
		`{"item":[{"produk_id":1,"qty":2}],"pembayaran":[{"metode":"edc","nominal":7000,"no_referensi":" 204518 "}]}`, 201)
	byr := m["pembayaran"].([]any)[0].(map[string]any)
	if byr["no_referensi"] != "204518" || byr["kembalian"] != 0.0 {
		t.Errorf("edc: %v", byr)
	}
}

func TestValidasiMasukan(t *testing.T) {
	e := siapkan(t)
	bayar := `"pembayaran":[{"metode":"tunai","nominal":100000}]`
	for nama, body := range map[string]string{
		"bukan json":          `bukan json`,
		"dua objek":           `{"item":[{"produk_id":1,"qty":1}],` + bayar + `}{}`,
		"field tak dikenal":   `{"item":[{"produk_id":1,"qty":1,"harga_jual":1}],` + bayar + `}`,
		"harga di level atas": `{"item":[{"produk_id":1,"qty":1}],"total":1,` + bayar + `}`,
		"tanpa item":          `{"item":[],` + bayar + `}`,
		"tanpa pembayaran":    `{"item":[{"produk_id":1,"qty":1}],"pembayaran":[]}`,
		"qty nol":             `{"item":[{"produk_id":1,"qty":0}],` + bayar + `}`,
		"qty negatif":         `{"item":[{"produk_id":1,"qty":-1}],` + bayar + `}`,
		"qty terlalu besar":   `{"item":[{"produk_id":1,"qty":10001}],` + bayar + `}`,
		"produk_id nol":       `{"item":[{"produk_id":0,"qty":1}],` + bayar + `}`,
		"produk kembar":       `{"item":[{"produk_id":1,"qty":1},{"produk_id":1,"qty":1}],` + bayar + `}`,
		"metode asing":        `{"item":[{"produk_id":1,"qty":1}],"pembayaran":[{"metode":"kredit","nominal":5000}]}`,
		"nominal nol":         `{"item":[{"produk_id":1,"qty":1}],"pembayaran":[{"metode":"tunai","nominal":0}]}`,
		"nominal negatif":     `{"item":[{"produk_id":1,"qty":1}],"pembayaran":[{"metode":"tunai","nominal":-5}]}`,
		"edc tanpa referensi": `{"item":[{"produk_id":1,"qty":1}],"pembayaran":[{"metode":"edc","nominal":3500}]}`,
		"referensi kontrol":   `{"item":[{"produk_id":1,"qty":1}],"pembayaran":[{"metode":"qris","nominal":3500,"no_referensi":"a\u0000b"}]}`,
		"referensi panjang":   `{"item":[{"produk_id":1,"qty":1}],"pembayaran":[{"metode":"qris","nominal":3500,"no_referensi":"` + strings.Repeat("9", 101) + `"}]}`,
		"ukuran struk":        `{"item":[{"produk_id":1,"qty":1}],"ukuran_struk":"A4",` + bayar + `}`,
	} {
		t.Run(nama, func(t *testing.T) {
			e.wajib(t, idKasir, pathJual, body, 400)
		})
	}
	if len(e.store.diterima) != 0 {
		t.Errorf("masukan tidak valid tidak boleh sampai ke store")
	}
}

func TestErrorStoreDipetakan(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
	}{
		{ErrShiftTutup, 409},
		{ErrStokKurang, 409},
		{ErrProdukTidakAda, 422},
		{ErrTotalNol, 422},
		{ErrBayarKurang, 422},
		{ErrKembalianTunai, 422},
		{errors.New("pq: koneksi putus ke 10.0.0.5"), 500},
	} {
		e := siapkan(t)
		e.store.gagal = c.err
		rec, m := e.kirim(idKasir, pathJual, jualPas)
		if rec.Code != c.want {
			t.Errorf("%v: got %d, want %d", c.err, rec.Code, c.want)
		}
		if c.want == 500 && strings.Contains(m["error"].(string), "10.0.0.5") {
			t.Errorf("detail error internal bocor: %v", m)
		}
	}
}

func TestJualGagalTidakMengubahStok(t *testing.T) {
	e := siapkan(t)
	for nama, c := range map[string]struct {
		pengguna int64
		body     string
		want     int
	}{
		"stok kurang":     {idKasir, `{"item":[{"produk_id":1,"qty":1},{"produk_id":2,"qty":6}],"pembayaran":[{"metode":"tunai","nominal":99999}]}`, 409},
		"produk nonaktif": {idKasir, `{"item":[{"produk_id":1,"qty":1},{"produk_id":3,"qty":1}],"pembayaran":[{"metode":"tunai","nominal":99999}]}`, 422},
		"produk tak ada":  {idKasir, `{"item":[{"produk_id":1,"qty":1},{"produk_id":99,"qty":1}],"pembayaran":[{"metode":"tunai","nominal":99999}]}`, 422},
		"bayar kurang":    {idKasir, `{"item":[{"produk_id":1,"qty":2}],"pembayaran":[{"metode":"tunai","nominal":6999}]}`, 422},
		"tanpa shift":     {idKasirTanpa, jualPas, 409},
	} {
		t.Run(nama, func(t *testing.T) {
			e.wajib(t, c.pengguna, pathJual, c.body, c.want)
		})
	}
	if e.store.produk[[2]int64{1, 1}].Stok != 100 || e.store.produk[[2]int64{1, 2}].Stok != 5 || len(e.store.mutasi) != 0 {
		t.Errorf("stok/mutasi berubah walau penjualan gagal: %+v %+v", e.store.produk[[2]int64{1, 1}], e.store.mutasi)
	}
}

func TestStokHabisBertahap(t *testing.T) {
	e := siapkan(t)
	body := `{"item":[{"produk_id":2,"qty":5}],"pembayaran":[{"metode":"qris","nominal":25000}]}`
	e.wajib(t, idKasir, pathJual, body, 201)
	e.wajib(t, idKasir, pathJual, body, 409) // stok sudah 0
}

func TestAlokasiBayar(t *testing.T) {
	for nama, c := range map[string]struct {
		total int64
		bayar []Bayar
		want  []int64 // kembalian per baris
		err   error
	}{
		"pas":                {7000, []Bayar{{"qris", 7000, "r1"}}, []int64{0}, nil},
		"tunai lebih":        {7000, []Bayar{{"tunai", 10000, ""}}, []int64{3000}, nil},
		"campuran":           {10000, []Bayar{{"qris", 4000, "r"}, {"tunai", 10000, ""}}, []int64{0, 4000}, nil},
		"dua tunai":          {10000, []Bayar{{"tunai", 6000, ""}, {"tunai", 7000, ""}}, []int64{3000, 0}, nil},
		"nontunai berlebih":  {7000, []Bayar{{"qris", 8000, "r"}}, nil, ErrKembalianTunai},
		"tunai dikembalikan": {10000, []Bayar{{"transfer", 10000, ""}, {"tunai", 500, ""}}, []int64{0, 500}, nil},
		"melebihi tunai":     {10000, []Bayar{{"qris", 11000, "r"}, {"tunai", 500, ""}}, nil, ErrKembalianTunai},
		"kurang":             {7000, []Bayar{{"tunai", 6999, ""}}, nil, ErrBayarKurang},
		"total nol":          {0, []Bayar{{"tunai", 1000, ""}}, nil, ErrTotalNol},
	} {
		t.Run(nama, func(t *testing.T) {
			got, err := AlokasiBayar(c.total, c.bayar)
			if !errors.Is(err, c.err) {
				t.Fatalf("err = %v, want %v", err, c.err)
			}
			for i, w := range c.want {
				if got[i].Kembalian != w {
					t.Errorf("kembalian[%d] = %d, want %d", i, got[i].Kembalian, w)
				}
			}
		})
	}
}

func TestSusunItem(t *testing.T) {
	b := BarisStok{ProdukID: 1, Aktif: true, Stok: 3, HargaJual: 1500}
	it, err := SusunItem(ItemMasuk{1, 3}, b)
	if err != nil || it.Subtotal != 4500 || it.Qty != 3 {
		t.Errorf("stok pas: %+v %v", it, err)
	}
	if _, err := SusunItem(ItemMasuk{1, 4}, b); !errors.Is(err, ErrStokKurang) {
		t.Errorf("stok kurang: %v", err)
	}
	b.Aktif = false
	if _, err := SusunItem(ItemMasuk{1, 1}, b); !errors.Is(err, ErrProdukTidakAda) {
		t.Errorf("nonaktif: %v", err)
	}
}

func TestNomorTransaksiDanPeriodeWIB(t *testing.T) {
	// 20:00 UTC tanggal 11 = 03:00 WIB tanggal 12: hari kalender toko adalah tanggal 12.
	waktu := time.Date(2025, 5, 11, 20, 0, 0, 0, time.UTC)
	if got := Periode(waktu); got != "250512" {
		t.Errorf("Periode = %q", got)
	}
	if got := NomorTransaksi("SDA", waktu, 7); got != "TRX-SDA-250512-0007" {
		t.Errorf("nomor = %q", got)
	}
	if got := NomorTransaksi("SDA", waktu, 12345); got != "TRX-SDA-250512-12345" {
		t.Errorf("nomor besar = %q", got)
	}
	if n := len(NomorTransaksi("1234567890", waktu, 99999999)); n > 40 {
		t.Errorf("nomor %d karakter melebihi batas kolom 40", n)
	}
}
