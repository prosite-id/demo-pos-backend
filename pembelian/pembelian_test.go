package pembelian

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

type produkMem struct {
	Barcode, Nama string
	Aktif         bool
	HargaBeli     int64
	Stok          map[int64]int // per cabang
}

type mutasi struct {
	CabangID, ProdukID int64
	Qty, StokSetelah   int
}

// storeMemori meniru kontrak StoreSQL: semua pemeriksaan dilakukan sebelum data disentuh,
// sehingga permintaan yang gagal tidak mengubah apa pun.
type storeMemori struct {
	supplier map[int64]*Supplier
	produk   map[int64]*produkMem
	po       map[int64]*PO
	mutasi   []mutasi
	penerima int64
	diterima []Penerimaan
	urutPO   int
}

func (s *storeMemori) BuatSupplier(_ context.Context, d DataSupplier) (*Supplier, error) {
	x := &Supplier{ID: int64(len(s.supplier) + 1), Nama: d.Nama, Telepon: d.Telepon, Alamat: d.Alamat, Aktif: true}
	s.supplier[x.ID] = x
	return x, nil
}

func (s *storeMemori) UbahSupplier(_ context.Context, id int64, d DataSupplier) (*Supplier, error) {
	x, ok := s.supplier[id]
	if !ok {
		return nil, ErrSupplierTidakAda
	}
	x.Nama, x.Telepon, x.Alamat, x.Aktif = d.Nama, d.Telepon, d.Alamat, d.Aktif
	c := *x
	return &c, nil
}

func (s *storeMemori) DaftarSupplier(_ context.Context, semua bool) ([]Supplier, error) {
	var out []Supplier
	for id := int64(1); id <= int64(len(s.supplier)); id++ {
		if x := s.supplier[id]; semua || x.Aktif {
			out = append(out, *x)
		}
	}
	return out, nil
}

func (s *storeMemori) BuatPO(_ context.Context, p Pesanan) (*PO, error) {
	sp, ok := s.supplier[p.SupplierID]
	switch {
	case p.CabangID != 1 && p.CabangID != 2: // hanya cabang 1 dan 2 yang ada
		return nil, ErrCabangTidakAda
	case !ok:
		return nil, ErrSupplierTidakAda
	case !sp.Aktif:
		return nil, ErrSupplierNonaktif
	}
	po := &PO{ID: int64(len(s.po) + 1), CabangID: p.CabangID, SupplierID: p.SupplierID, SupplierNama: sp.Nama,
		Tanggal: TanggalPO(p.Waktu), Status: StatusMenunggu, Total: TotalPO(p.Item), DibuatOleh: p.PembuatID, DibuatPada: p.Waktu}
	for _, it := range p.Item {
		pr, ok := s.produk[it.ProdukID]
		if !ok || !pr.Aktif {
			return nil, ErrProdukTidakAda
		}
		po.Item = append(po.Item, ItemPO{ID: int64(len(po.Item) + 1), ProdukID: it.ProdukID, Barcode: pr.Barcode, Nama: pr.Nama,
			Qty: it.Qty, HargaBeli: it.HargaBeli, Subtotal: int64(it.Qty) * it.HargaBeli})
	}
	s.urutPO++
	po.Nomor = NomorPO("TU", p.Waktu, s.urutPO)
	s.po[po.ID] = po
	return po, nil
}

func (s *storeMemori) AmbilPO(_ context.Context, cabangID, poID int64) (*PO, error) {
	po, ok := s.po[poID]
	if !ok || po.CabangID != cabangID {
		return nil, ErrPOTidakAda
	}
	c := *po
	return &c, nil
}

func (s *storeMemori) DaftarPO(_ context.Context, cabangID int64, status string) ([]PO, error) {
	var out []PO
	for id := int64(len(s.po)); id >= 1; id-- {
		if po := s.po[id]; po.CabangID == cabangID && (status == "" || po.Status == status) {
			c := *po
			c.Item = nil
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *storeMemori) BatalkanPO(ctx context.Context, cabangID, poID int64) (*PO, error) {
	po, err := s.AmbilPO(ctx, cabangID, poID)
	if err != nil {
		return nil, err
	}
	if err := PeriksaBatal(po.Status); err != nil {
		return nil, err
	}
	s.po[poID].Status = StatusBatal
	po.Status = StatusBatal
	return po, nil
}

func (s *storeMemori) Terima(_ context.Context, p Penerimaan) (*HasilPenerimaan, error) {
	s.diterima = append(s.diterima, p)
	po, ok := s.po[p.POID]
	if !ok || po.CabangID != p.CabangID {
		return nil, ErrPOTidakAda
	}
	baris := make([]BarisPO, len(po.Item))
	for i, it := range po.Item {
		baris[i] = BarisPO{ID: it.ID, ProdukID: it.ProdukID, Qty: it.Qty, QtyDiterima: it.QtyDiterima, HargaBeli: it.HargaBeli}
	}
	item, status, err := SusunPenerimaan(po.Status, baris, p.Item)
	if err != nil {
		return nil, err
	}
	s.penerima++
	for i, it := range item {
		pr := s.produk[it.ProdukID]
		pr.Stok[p.CabangID] += it.Qty
		pr.HargaBeli = it.HargaBeli
		item[i].StokSetelah = pr.Stok[p.CabangID]
		s.mutasi = append(s.mutasi, mutasi{p.CabangID, it.ProdukID, it.Qty, pr.Stok[p.CabangID]})
		for j := range po.Item {
			if po.Item[j].ID == it.POItemID {
				po.Item[j].QtyDiterima += it.Qty
			}
		}
	}
	po.Status = status
	return &HasilPenerimaan{ID: s.penerima, POID: po.ID, NomorPO: po.Nomor, StatusPO: status, DiterimaOleh: p.PenerimaID,
		DiterimaPada: p.Waktu, Catatan: p.Catatan, Item: item}, nil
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
	idKepalaLain = 4 // kepala toko cabang 2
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
		idKepalaLain: {ID: idKepalaLain, NamaPengguna: "joko.kepala", Peran: auth.PeranKepalaToko, CabangID: ptr(2), Aktif: true},
	}
	l, err := auth.NewLayanan(pengguna, pt, auth.Opsi{Iterasi: 10})
	if err != nil {
		t.Fatal(err)
	}
	st := &storeMemori{
		supplier: map[int64]*Supplier{
			1: {ID: 1, Nama: "CV Sumber Rejeki", Aktif: true},
			2: {ID: 2, Nama: "UD Lama", Aktif: false},
		},
		produk: map[int64]*produkMem{
			1: {Barcode: "8991002101234", Nama: "Indomie Goreng", Aktif: true, HargaBeli: 2800, Stok: map[int64]int{1: 10}},
			2: {Barcode: "8992222000011", Nama: "Teh Botol", Aktif: true, HargaBeli: 3900, Stok: map[int64]int{}},
			3: {Barcode: "8993333000022", Nama: "Produk Lama", Aktif: false, Stok: map[int64]int{}},
		},
		po: map[int64]*PO{},
	}
	mux := http.NewServeMux()
	Daftarkan(mux, l, st)
	e := &env{mux: mux, store: st, token: map[int64]string{}}
	for id := range pengguna {
		e.token[id], _ = pt.Buat(id, time.Hour)
	}
	return e
}

func (e *env) minta(metode string, id int64, path, body string) (*httptest.ResponseRecorder, map[string]any) {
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

const poDua = `{"supplier_id":1,"item":[{"produk_id":1,"qty":10,"harga_beli":2800},{"produk_id":2,"qty":5,"harga_beli":3900}]}`

func (e *env) buatPO(t *testing.T) {
	t.Helper()
	if rec, _ := e.minta("POST", idKepalaToko, "/api/cabang/1/po", poDua); rec.Code != 201 {
		t.Fatalf("buat PO: %d %s", rec.Code, rec.Body)
	}
}

// ---------------------------------------------------------------- hak akses

func TestHakAkses(t *testing.T) {
	e := siapkan(t)
	for _, c := range []struct {
		nama, metode string
		id           int64
		path, body   string
		want         int
	}{
		{"tanpa login", "POST", 0, "/api/cabang/1/po", poDua, 401},
		{"kasir tidak boleh buat PO", "POST", idKasir, "/api/cabang/1/po", poDua, 403},
		{"kasir tidak boleh lihat PO (harga beli)", "GET", idKasir, "/api/cabang/1/po", "", 403},
		{"kasir tidak boleh lihat supplier", "GET", idKasir, "/api/supplier", "", 403},
		{"kasir tidak boleh terima barang", "POST", idKasir, "/api/cabang/1/po/1/penerimaan", `{"item":[{"produk_id":1,"qty":1}]}`, 403},
		{"kepala toko tidak boleh buat supplier", "POST", idKepalaToko, "/api/supplier", `{"nama":"X"}`, 403},
		{"kepala toko tidak boleh ubah supplier", "PUT", idKepalaToko, "/api/supplier/1", `{"nama":"X","aktif":true}`, 403},
		{"kepala toko cabang lain ditolak", "POST", idKepalaLain, "/api/cabang/1/po", poDua, 403},
		{"owner tidak boleh terima barang (hanya Kepala Toko)", "POST", idOwner, "/api/cabang/1/po/1/penerimaan", `{"item":[{"produk_id":1,"qty":1}]}`, 403},
	} {
		if rec, _ := e.minta(c.metode, c.id, c.path, c.body); rec.Code != c.want {
			t.Errorf("%s: got %d, want %d (%s)", c.nama, rec.Code, c.want, rec.Body)
		}
	}
	if len(e.store.po) != 0 || len(e.store.diterima) != 0 {
		t.Error("permintaan yang ditolak tidak boleh sampai ke store")
	}
}

func TestOwnerBolehBuatPOCabangMana_Pun(t *testing.T) {
	e := siapkan(t)
	if rec, _ := e.minta("POST", idOwner, "/api/cabang/2/po", poDua); rec.Code != 201 {
		t.Fatalf("owner buat PO cabang 2: %d %s", rec.Code, rec.Body)
	}
}

// Owner boleh mengakses semua ID cabang, jadi cabang yang tidak ada harus 404, bukan 500.
func TestBuatPOCabangTidakAda(t *testing.T) {
	e := siapkan(t)
	if rec, _ := e.minta("POST", idOwner, "/api/cabang/99/po", poDua); rec.Code != 404 {
		t.Errorf("cabang tak ada: got %d (%s), want 404", rec.Code, rec.Body)
	}
}

// ---------------------------------------------------------------- supplier

func TestSupplierBuatUbahDaftar(t *testing.T) {
	e := siapkan(t)
	rec, m := e.minta("POST", idOwner, "/api/supplier", `{"nama":"  PT Distribusi Jaya ","telepon":"0318881234","alamat":"Sidoarjo"}`)
	if rec.Code != 201 || m["nama"] != "PT Distribusi Jaya" || m["aktif"] != true {
		t.Fatalf("buat: %d %v", rec.Code, m)
	}
	if rec, _ := e.minta("PUT", idOwner, "/api/supplier/3", `{"nama":"PT Distribusi Jaya","aktif":false}`); rec.Code != 200 {
		t.Fatalf("ubah: %d %s", rec.Code, rec.Body)
	}
	if rec, _ := e.minta("PUT", idOwner, "/api/supplier/99", `{"nama":"X","aktif":true}`); rec.Code != 404 {
		t.Errorf("supplier tak ada: got %d", rec.Code)
	}
	// Daftar bawaan hanya yang aktif; Kepala Toko boleh membaca.
	rec, _ = e.minta("GET", idKepalaToko, "/api/supplier", "")
	var aktif []Supplier
	_ = json.Unmarshal(rec.Body.Bytes(), &aktif)
	if rec.Code != 200 || len(aktif) != 1 || aktif[0].ID != 1 {
		t.Errorf("daftar aktif: %d %s", rec.Code, rec.Body)
	}
	rec, _ = e.minta("GET", idOwner, "/api/supplier?aktif=semua", "")
	var semua []Supplier
	_ = json.Unmarshal(rec.Body.Bytes(), &semua)
	if len(semua) != 3 {
		t.Errorf("daftar semua: %s", rec.Body)
	}
	if rec, _ := e.minta("GET", idOwner, "/api/supplier?aktif=x", ""); rec.Code != 400 {
		t.Errorf("filter aktif tidak valid: got %d", rec.Code)
	}
}

func TestSupplierValidasi(t *testing.T) {
	e := siapkan(t)
	for nama, c := range map[string]struct{ metode, path, body string }{
		"nama kosong":          {"POST", "/api/supplier", `{"nama":"  "}`},
		"nama terlalu panjang": {"POST", "/api/supplier", `{"nama":"` + strings.Repeat("a", 151) + `"}`},
		"telepon panjang":      {"POST", "/api/supplier", `{"nama":"X","telepon":"` + strings.Repeat("1", 31) + `"}`},
		"alamat kontrol":       {"POST", "/api/supplier", `{"nama":"X","alamat":"a\u0000b"}`},
		"field asing":          {"POST", "/api/supplier", `{"nama":"X","id":9}`},
		"aktif pada buat":      {"POST", "/api/supplier", `{"nama":"X","aktif":false}`},
		"aktif wajib pada PUT": {"PUT", "/api/supplier/1", `{"nama":"X"}`},
		"id tidak valid":       {"PUT", "/api/supplier/abc", `{"nama":"X","aktif":true}`},
	} {
		if rec, _ := e.minta(c.metode, idOwner, c.path, c.body); rec.Code != 400 {
			t.Errorf("%s: got %d, want 400", nama, rec.Code)
		}
	}
}

// ---------------------------------------------------------------- PO

func TestBuatPO(t *testing.T) {
	e := siapkan(t)
	rec, m := e.minta("POST", idKepalaToko, "/api/cabang/1/po", poDua)
	if rec.Code != 201 {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if m["status"] != "menunggu" || m["total"] != float64(10*2800+5*3900) || m["supplier_nama"] != "CV Sumber Rejeki" {
		t.Errorf("isi PO: %v", m)
	}
	if n, _ := m["nomor"].(string); !strings.HasPrefix(n, "PO-TU-") || !strings.HasSuffix(n, "-0001") {
		t.Errorf("nomor PO: %v", m["nomor"])
	}
	// Stok dan harga beli tidak berubah sebelum barang diterima.
	if e.store.produk[1].Stok[1] != 10 || e.store.produk[1].HargaBeli != 2800 || len(e.store.mutasi) != 0 {
		t.Error("membuat PO tidak boleh mengubah stok/harga beli")
	}
}

func TestBuatPOValidasi(t *testing.T) {
	e := siapkan(t)
	item := func(s string) string { return `{"supplier_id":1,"item":[` + s + `]}` }
	for nama, c := range map[string]struct {
		body string
		want int
	}{
		"tanpa item":          {`{"supplier_id":1,"item":[]}`, 400},
		"supplier kosong":     {`{"item":[{"produk_id":1,"qty":1,"harga_beli":1}]}`, 400},
		"qty nol":             {item(`{"produk_id":1,"qty":0,"harga_beli":1}`), 400},
		"qty terlalu besar":   {item(`{"produk_id":1,"qty":100001,"harga_beli":1}`), 400},
		"harga nol":           {item(`{"produk_id":1,"qty":1,"harga_beli":0}`), 400},
		"harga negatif":       {item(`{"produk_id":1,"qty":1,"harga_beli":-1}`), 400},
		"harga terlalu besar": {item(`{"produk_id":1,"qty":1,"harga_beli":1000000001}`), 400},
		"produk ganda":        {item(`{"produk_id":1,"qty":1,"harga_beli":1},{"produk_id":1,"qty":2,"harga_beli":1}`), 400},
		"field asing":         {item(`{"produk_id":1,"qty":1,"harga_beli":1,"diskon":5}`), 400},
		"supplier tak ada":    {`{"supplier_id":99,"item":[{"produk_id":1,"qty":1,"harga_beli":1}]}`, 404},
		"supplier nonaktif":   {`{"supplier_id":2,"item":[{"produk_id":1,"qty":1,"harga_beli":1}]}`, 422},
		"produk tak ada":      {item(`{"produk_id":99,"qty":1,"harga_beli":1}`), 422},
		"produk nonaktif":     {item(`{"produk_id":3,"qty":1,"harga_beli":1}`), 422},
	} {
		if rec, _ := e.minta("POST", idKepalaToko, "/api/cabang/1/po", c.body); rec.Code != c.want {
			t.Errorf("%s: got %d, want %d (%s)", nama, rec.Code, c.want, rec.Body)
		}
	}
	if len(e.store.po) != 0 {
		t.Error("PO tidak valid tidak boleh tersimpan")
	}
}

func TestDaftarDanAmbilPO(t *testing.T) {
	e := siapkan(t)
	e.buatPO(t)
	rec, _ := e.minta("GET", idKepalaToko, "/api/cabang/1/po?status=menunggu", "")
	var daftar []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &daftar)
	if rec.Code != 200 || len(daftar) != 1 || daftar[0]["item"] != nil {
		t.Errorf("daftar: %d %s", rec.Code, rec.Body)
	}
	if rec, _ := e.minta("GET", idKepalaToko, "/api/cabang/1/po?status=diterima", ""); rec.Body.String() != "[]\n" {
		t.Errorf("daftar kosong harus []: %q", rec.Body)
	}
	if rec, _ := e.minta("GET", idKepalaToko, "/api/cabang/1/po?status=ngawur", ""); rec.Code != 400 {
		t.Errorf("status tidak valid: got %d", rec.Code)
	}
	rec, m := e.minta("GET", idKepalaToko, "/api/cabang/1/po/1", "")
	if items, _ := m["item"].([]any); rec.Code != 200 || len(items) != 2 {
		t.Errorf("rincian: %d %s", rec.Code, rec.Body)
	}
	if rec, _ := e.minta("GET", idKepalaToko, "/api/cabang/1/po/9", ""); rec.Code != 404 {
		t.Errorf("PO tak ada: got %d", rec.Code)
	}
	// PO milik cabang 1 tidak terlihat dari cabang 2.
	if rec, _ := e.minta("GET", idKepalaLain, "/api/cabang/2/po/1", ""); rec.Code != 404 {
		t.Errorf("PO cabang lain: got %d", rec.Code)
	}
	if rec, _ := e.minta("GET", idKepalaToko, "/api/cabang/1/po/abc", ""); rec.Code != 400 {
		t.Errorf("id PO tidak valid: got %d", rec.Code)
	}
}

func TestBatalPO(t *testing.T) {
	e := siapkan(t)
	e.buatPO(t)
	if rec, m := e.minta("POST", idKepalaToko, "/api/cabang/1/po/1/batal", ""); rec.Code != 200 || m["status"] != "batal" {
		t.Fatalf("batal: %d %s", rec.Code, rec.Body)
	}
	if rec, _ := e.minta("POST", idKepalaToko, "/api/cabang/1/po/1/batal", ""); rec.Code != 409 {
		t.Errorf("batal dua kali: got %d", rec.Code)
	}
	if rec, _ := e.minta("POST", idKepalaToko, "/api/cabang/1/po/1/penerimaan", `{"item":[{"produk_id":1,"qty":1}]}`); rec.Code != 409 {
		t.Errorf("terima PO batal: got %d", rec.Code)
	}
	if rec, _ := e.minta("POST", idKepalaToko, "/api/cabang/1/po/9/batal", ""); rec.Code != 404 {
		t.Errorf("batal PO tak ada: got %d", rec.Code)
	}
}

// ---------------------------------------------------------------- penerimaan

func TestPenerimaanParsialLaluPenuh(t *testing.T) {
	e := siapkan(t)
	e.buatPO(t)

	// Harga beli PO produk 1 diubah dulu agar terlihat bahwa penerimaan memperbarui harga beli produk.
	e.store.po[1].Item[0].HargaBeli = 3000

	// Penerimaan sebagian: produk 1 diterima 4 dari 10.
	rec, m := e.minta("POST", idKepalaToko, "/api/cabang/1/po/1/penerimaan",
		`{"item":[{"produk_id":1,"qty":4}],"catatan":"  kiriman pagi "}`)
	if rec.Code != 201 || m["status_po"] != "diterima_sebagian" || m["catatan"] != "kiriman pagi" {
		t.Fatalf("terima sebagian: %d %s", rec.Code, rec.Body)
	}
	if got := e.store.produk[1].Stok[1]; got != 14 {
		t.Errorf("stok produk 1 = %d, want 14", got)
	}
	if got := e.store.produk[1].HargaBeli; got != 3000 {
		t.Errorf("harga beli produk 1 = %d, want 3000", got)
	}
	if got := e.store.produk[2].HargaBeli; got != 3900 {
		t.Errorf("harga beli produk 2 tidak boleh berubah: %d", got)
	}
	items, _ := m["item"].([]any)
	if first, _ := items[0].(map[string]any); len(items) != 1 || first["stok_setelah"] != float64(14) {
		t.Errorf("item hasil: %v", m["item"])
	}

	// Melebihi sisa ditolak dan tidak mengubah stok.
	if rec, _ := e.minta("POST", idKepalaToko, "/api/cabang/1/po/1/penerimaan", `{"item":[{"produk_id":1,"qty":7}]}`); rec.Code != 422 {
		t.Errorf("melebihi sisa: got %d", rec.Code)
	}
	if got := e.store.produk[1].Stok[1]; got != 14 {
		t.Errorf("penerimaan gagal mengubah stok: %d", got)
	}

	// Sisa diterima. Produk 2 belum punya stok di cabang 1.
	rec, m = e.minta("POST", idKepalaToko, "/api/cabang/1/po/1/penerimaan",
		`{"item":[{"produk_id":1,"qty":6},{"produk_id":2,"qty":5}]}`)
	if rec.Code != 201 || m["status_po"] != "diterima" {
		t.Fatalf("terima sisa: %d %s", rec.Code, rec.Body)
	}
	if e.store.produk[1].Stok[1] != 20 || e.store.produk[2].Stok[1] != 5 {
		t.Errorf("stok akhir: %v %v", e.store.produk[1].Stok, e.store.produk[2].Stok)
	}
	if e.store.produk[1].HargaBeli != 3000 {
		t.Errorf("harga beli produk 1 = %d, want harga PO 3000", e.store.produk[1].HargaBeli)
	}
	if len(e.store.mutasi) != 3 {
		t.Errorf("mutasi = %d, want 3 (satu per produk per penerimaan)", len(e.store.mutasi))
	}

	// PO yang sudah diterima penuh tidak bisa diterima lagi maupun dibatalkan.
	if rec, _ := e.minta("POST", idKepalaToko, "/api/cabang/1/po/1/penerimaan", `{"item":[{"produk_id":1,"qty":1}]}`); rec.Code != 409 {
		t.Errorf("terima lagi: got %d", rec.Code)
	}
	if rec, _ := e.minta("POST", idKepalaToko, "/api/cabang/1/po/1/batal", ""); rec.Code != 409 {
		t.Errorf("batal PO diterima: got %d", rec.Code)
	}
}

func TestPenerimaanSebagianTidakBisaDibatalkan(t *testing.T) {
	e := siapkan(t)
	e.buatPO(t)
	e.minta("POST", idKepalaToko, "/api/cabang/1/po/1/penerimaan", `{"item":[{"produk_id":1,"qty":1}]}`)
	if rec, _ := e.minta("POST", idKepalaToko, "/api/cabang/1/po/1/batal", ""); rec.Code != 409 {
		t.Errorf("batal PO diterima sebagian: got %d", rec.Code)
	}
}

func TestPenerimaanValidasi(t *testing.T) {
	e := siapkan(t)
	e.buatPO(t)
	for nama, c := range map[string]struct {
		path, body string
		want       int
	}{
		"tanpa item":         {"/api/cabang/1/po/1/penerimaan", `{"item":[]}`, 400},
		"qty nol":            {"/api/cabang/1/po/1/penerimaan", `{"item":[{"produk_id":1,"qty":0}]}`, 400},
		"override harga":     {"/api/cabang/1/po/1/penerimaan", `{"item":[{"produk_id":1,"qty":1,"harga_beli":0}]}`, 400},
		"override harga 2":   {"/api/cabang/1/po/1/penerimaan", `{"item":[{"produk_id":1,"qty":1,"harga_beli":3000}]}`, 400},
		"produk ganda":       {"/api/cabang/1/po/1/penerimaan", `{"item":[{"produk_id":1,"qty":1},{"produk_id":1,"qty":1}]}`, 400},
		"catatan panjang":    {"/api/cabang/1/po/1/penerimaan", `{"item":[{"produk_id":1,"qty":1}],"catatan":"` + strings.Repeat("a", 501) + `"}`, 400},
		"field asing":        {"/api/cabang/1/po/1/penerimaan", `{"item":[{"produk_id":1,"qty":1}],"stok":9}`, 400},
		"produk bukan di PO": {"/api/cabang/1/po/1/penerimaan", `{"item":[{"produk_id":3,"qty":1}]}`, 422},
		"PO tak ada":         {"/api/cabang/1/po/9/penerimaan", `{"item":[{"produk_id":1,"qty":1}]}`, 404},
		"id PO tidak valid":  {"/api/cabang/1/po/x/penerimaan", `{"item":[{"produk_id":1,"qty":1}]}`, 400},
	} {
		if rec, _ := e.minta("POST", idKepalaToko, c.path, c.body); rec.Code != c.want {
			t.Errorf("%s: got %d, want %d (%s)", nama, rec.Code, c.want, rec.Body)
		}
	}
	if e.store.produk[1].Stok[1] != 10 || len(e.store.mutasi) != 0 {
		t.Error("penerimaan yang ditolak tidak boleh mengubah stok")
	}
}

// ---------------------------------------------------------------- aturan murni

func TestSusunPenerimaan(t *testing.T) {
	baris := []BarisPO{{ID: 1, ProdukID: 10, Qty: 5, QtyDiterima: 2, HargaBeli: 100}, {ID: 2, ProdukID: 20, Qty: 3, HargaBeli: 200}}

	for _, c := range []struct {
		nama   string
		status string
		terima []ItemTerima
		err    error
	}{
		{"PO batal", StatusBatal, []ItemTerima{{ProdukID: 10, Qty: 1}}, ErrPOSudahSelesai},
		{"PO diterima", StatusDiterima, []ItemTerima{{ProdukID: 10, Qty: 1}}, ErrPOSudahSelesai},
		{"kosong", StatusMenunggu, nil, ErrPenerimaanKosong},
		{"bukan item PO", StatusMenunggu, []ItemTerima{{ProdukID: 99, Qty: 1}}, ErrItemBukanPO},
		{"melebihi sisa", StatusDiterimaSebagian, []ItemTerima{{ProdukID: 10, Qty: 4}}, ErrQtyMelebihiSisa},
		{"qty nol", StatusMenunggu, []ItemTerima{{ProdukID: 10, Qty: 0}}, ErrQtyMelebihiSisa},
		{"duplikat", StatusMenunggu, []ItemTerima{{ProdukID: 10, Qty: 1}, {ProdukID: 10, Qty: 1}}, ErrDuplikatItem},
	} {
		if _, _, err := SusunPenerimaan(c.status, baris, c.terima); !errors.Is(err, c.err) {
			t.Errorf("%s: err = %v, want %v", c.nama, err, c.err)
		}
	}

	item, status, err := SusunPenerimaan(StatusDiterimaSebagian, baris, []ItemTerima{{ProdukID: 10, Qty: 3}, {ProdukID: 20, Qty: 1}})
	if err != nil || status != StatusDiterimaSebagian {
		t.Fatalf("sebagian: %v %q", err, status)
	}
	// Harga beli selalu harga di PO.
	if item[0].HargaBeli != 100 || item[0].POItemID != 1 || item[1].HargaBeli != 200 || item[1].POItemID != 2 {
		t.Errorf("harga/po_item: %+v", item)
	}
	if baris[0].QtyDiterima != 2 {
		t.Error("SusunPenerimaan tidak boleh mengubah masukan")
	}
	if _, status, _ := SusunPenerimaan(StatusDiterimaSebagian, baris, []ItemTerima{{ProdukID: 10, Qty: 3}, {ProdukID: 20, Qty: 3}}); status != StatusDiterima {
		t.Errorf("semua terpenuhi: status = %q", status)
	}
}

func TestNomorDanTanggalPO(t *testing.T) {
	// 2025-05-31 18:00 UTC = 2025-06-01 01:00 WIB: periode mengikuti hari kalender WIB.
	w := time.Date(2025, 5, 31, 18, 0, 0, 0, time.UTC)
	if got := NomorPO("TU", w, 7); got != "PO-TU-2506-0007" {
		t.Errorf("nomor = %q", got)
	}
	if got := TanggalPO(w); got != "2025-06-01" {
		t.Errorf("tanggal = %q", got)
	}
}

func TestTotalPO(t *testing.T) {
	if got := TotalPO([]ItemPesanan{{Qty: 100_000, HargaBeli: 1_000_000_000}, {Qty: 2, HargaBeli: 50}}); got != 100_000_000_000_100 {
		t.Errorf("total = %d", got)
	}
}

func TestTulisErrorStoreTidakMembocorkanGalatInternal(t *testing.T) {
	rec := httptest.NewRecorder()
	tulisErrorStore(rec, errors.New("pq: koneksi ke 10.0.0.5 gagal"))
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "10.0.0.5") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}
