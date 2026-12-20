package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const rahasiaUji = "rahasia-uji-yang-cukup-panjang-32-byte!!"

type storeMemori struct{ data map[int64]*Pengguna }

func (s *storeMemori) PenggunaByNama(_ context.Context, nama string) (*Pengguna, error) {
	for _, u := range s.data {
		if u.NamaPengguna == nama {
			c := *u
			return &c, nil
		}
	}
	return nil, ErrTidakDitemukan
}

func (s *storeMemori) PenggunaByID(_ context.Context, id int64) (*Pengguna, error) {
	if u, ok := s.data[id]; ok {
		c := *u
		return &c, nil
	}
	return nil, ErrTidakDitemukan
}

func ptr(n int64) *int64 { return &n }

// siapkan membuat layanan dengan: kasir(1, cabang 1), kepala toko(2, cabang 1), kepala toko lain(3, cabang 2),
// owner(4), kasir nonaktif(5). Sandi = nama + "-sandi", PIN kepala toko = "123456".
func siapkan(t *testing.T) (*Layanan, *storeMemori, *time.Time) {
	t.Helper()
	st := &storeMemori{data: map[int64]*Pengguna{}}
	waktu := time.Date(2026, 1, 5, 8, 0, 0, 0, time.UTC)
	pt, err := NewPenanda(rahasiaUji)
	if err != nil {
		t.Fatal(err)
	}
	pt.now = func() time.Time { return waktu }
	l, err := NewLayanan(st, pt, Opsi{Iterasi: 10})
	if err != nil {
		t.Fatal(err)
	}
	l.now = func() time.Time { return waktu }
	tambah := func(id int64, nama string, peran Peran, cabang *int64, aktif bool, pin string) {
		h, _ := l.HashSandi(nama + "-sandi")
		u := &Pengguna{ID: id, NamaPengguna: nama, NamaLengkap: nama, KataSandiHash: h, Peran: peran, CabangID: cabang, Aktif: aktif}
		if pin != "" {
			u.PinHash, _ = l.HashSandi(pin)
		}
		st.data[id] = u
	}
	tambah(1, "rina.kasir", PeranKasir, ptr(1), true, "")
	tambah(2, "budi.kepalatoko", PeranKepalaToko, ptr(1), true, "123456")
	tambah(3, "sari.kepalatoko", PeranKepalaToko, ptr(2), true, "654321")
	tambah(4, "wati.owner", PeranOwner, nil, true, "")
	tambah(5, "dedi.kasir", PeranKasir, ptr(1), false, "")
	return l, st, &waktu
}

func TestMatriksIzinTigaPeran(t *testing.T) {
	kasirBoleh := []Izin{IzinShiftBuka, IzinShiftTutup, IzinTransaksiJual, IzinTransaksiTahan, IzinStrukCetak}
	for _, i := range kasirBoleh {
		if !PeranKasir.Boleh(i) {
			t.Errorf("kasir seharusnya boleh %s", i)
		}
	}
	// Kasir tidak boleh menghapus transaksi/ubah harga, dan tidak boleh menyetujui void/refund.
	for _, i := range []Izin{"transaksi.hapus", "harga.ubah_manual", IzinHargaKelola, IzinPembatalanSetujui, IzinStokMasuk, IzinLaporanOmzet} {
		if PeranKasir.Boleh(i) {
			t.Errorf("kasir tidak boleh %s", i)
		}
	}
	for _, i := range []Izin{IzinStokMasuk, IzinStokOpname, IzinStokTransfer, IzinPembatalanSetujui} {
		if !PeranKepalaToko.Boleh(i) {
			t.Errorf("kepala toko seharusnya boleh %s", i)
		}
	}
	for _, i := range []Izin{IzinProdukKelola, IzinHargaKelola, IzinPromoKelola, IzinLaporanOmzet, IzinDashboardSemuaCabang, IzinLaporanHPP, IzinLaporanLabaKotor} {
		if PeranKepalaToko.Boleh(i) {
			t.Errorf("kepala toko tidak boleh %s", i)
		}
		if !PeranOwner.Boleh(i) {
			t.Errorf("owner seharusnya boleh %s", i)
		}
	}
	// Pembelian: Kasir tidak punya akses (PO memuat harga beli); supplier hanya dikelola Owner.
	if PeranKasir.Boleh(IzinPembelianKelola) || PeranKasir.Boleh(IzinSupplierKelola) {
		t.Error("kasir tidak boleh mengakses pembelian/supplier")
	}
	if !PeranKepalaToko.Boleh(IzinPembelianKelola) || PeranKepalaToko.Boleh(IzinSupplierKelola) {
		t.Error("kepala toko boleh mengelola PO, tetapi tidak boleh mengelola supplier")
	}
	if !PeranOwner.Boleh(IzinPembelianKelola) || !PeranOwner.Boleh(IzinSupplierKelola) {
		t.Error("owner seharusnya boleh mengelola PO dan supplier")
	}
	// Semua peran boleh melihat produk, tetapi hanya Owner yang mengelola produk dan harga.
	for _, p := range []Peran{PeranKasir, PeranKepalaToko, PeranOwner} {
		if !p.Boleh(IzinProdukLihat) {
			t.Errorf("%s seharusnya boleh %s", p, IzinProdukLihat)
		}
	}
	if Peran("admin").Boleh(IzinProdukLihat) {
		t.Error("peran tak dikenal tidak boleh melihat produk")
	}
	if Peran("admin").Boleh(IzinShiftBuka) || Peran("").Valid() {
		t.Error("peran tak dikenal harus ditolak")
	}
}

func TestBolehCabang(t *testing.T) {
	kasir := &Pengguna{Peran: PeranKasir, CabangID: ptr(1), Aktif: true}
	owner := &Pengguna{Peran: PeranOwner, Aktif: true}
	if !kasir.BolehCabang(1) || kasir.BolehCabang(2) {
		t.Error("kasir hanya boleh cabangnya sendiri")
	}
	if !owner.BolehCabang(1) || !owner.BolehCabang(99) {
		t.Error("owner boleh semua cabang")
	}
	if (&Pengguna{Peran: PeranKasir, Aktif: true}).BolehCabang(1) {
		t.Error("kasir tanpa cabang tidak boleh")
	}
	if (&Pengguna{Peran: PeranOwner, Aktif: false}).BolehCabang(1) {
		t.Error("akun nonaktif tidak boleh")
	}
}

func TestHashDanCocok(t *testing.T) {
	// Vektor uji PBKDF2-HMAC-SHA256 (RFC 7914 §11): P="passwd", S="salt", c=1, dkLen=64 (awalan 32 byte).
	got := pbkdf2SHA256([]byte("passwd"), []byte("salt"), 1, 32)
	want := "55ac046e56e3089fec1691c22544b605f94185216dde0465e68b9d57c20dacbc"
	if hex := toHex(got); hex != want {
		t.Fatalf("pbkdf2 = %s, want %s", hex, want)
	}
	p := Pengacak{Iterasi: 10}
	h1, _ := p.Hash("rahasia")
	h2, _ := p.Hash("rahasia")
	if h1 == h2 {
		t.Error("garam harus acak")
	}
	if len(h1) > 255 {
		t.Errorf("hash terlalu panjang untuk kolom: %d", len(h1))
	}
	if !Cocok(h1, "rahasia") || Cocok(h1, "salah") || Cocok(h1, "") {
		t.Error("verifikasi hash salah")
	}
	for _, buruk := range []string{"", "x", "bcrypt$1$a$b", "pbkdf2-sha256$0$AA$AA", "pbkdf2-sha256$999999999$AA$AA", "pbkdf2-sha256$10$!!$!!"} {
		if Cocok(buruk, "rahasia") {
			t.Errorf("hash cacat %q tidak boleh cocok", buruk)
		}
	}
}

func toHex(b []byte) string {
	const d = "0123456789abcdef"
	var sb strings.Builder
	for _, c := range b {
		sb.WriteByte(d[c>>4])
		sb.WriteByte(d[c&15])
	}
	return sb.String()
}

func TestTokenPenanda(t *testing.T) {
	if _, err := NewPenanda("pendek"); err != ErrRahasiaPendek {
		t.Errorf("rahasia pendek harus ditolak, got %v", err)
	}
	waktu := time.Date(2026, 1, 5, 8, 0, 0, 0, time.UTC)
	p, _ := NewPenanda(rahasiaUji)
	p.now = func() time.Time { return waktu }
	tok, _ := p.Buat(7, time.Hour)
	if id, err := p.Verifikasi(tok); err != nil || id != 7 {
		t.Fatalf("verifikasi = %d, %v", id, err)
	}
	// Dirusak: payload diganti dengan sub lain tetapi tanda tangan lama.
	data, sig, _ := strings.Cut(tok, ".")
	palsu, _ := p.Buat(8, time.Hour)
	dataPalsu, _, _ := strings.Cut(palsu, ".")
	for _, buruk := range []string{"", "abc", dataPalsu + "." + sig, data + ".", data + "." + sig + "x", "." + sig} {
		if _, err := p.Verifikasi(buruk); err != ErrTokenInvalid {
			t.Errorf("token %q harus invalid, got %v", buruk, err)
		}
	}
	// Ditandatangani rahasia lain.
	lain, _ := NewPenanda("rahasia-lain-yang-juga-cukup-panjang-ok")
	lain.now = p.now
	tl, _ := lain.Buat(7, time.Hour)
	if _, err := p.Verifikasi(tl); err != ErrTokenInvalid {
		t.Errorf("rahasia lain harus invalid, got %v", err)
	}
	waktu = waktu.Add(time.Hour)
	if _, err := p.Verifikasi(tok); err != ErrTokenKedaluwarsa {
		t.Errorf("harus kedaluwarsa, got %v", err)
	}
}

func TestLogin(t *testing.T) {
	l, _, _ := siapkan(t)
	ctx := context.Background()
	tok, _, u, err := l.Login(ctx, "rina.kasir", "rina.kasir-sandi")
	if err != nil || tok == "" || u.Peran != PeranKasir {
		t.Fatalf("login gagal: %v", err)
	}
	for _, c := range [][2]string{{"rina.kasir", "salah"}, {"tidak.ada", "x"}, {"dedi.kasir", "dedi.kasir-sandi"}} {
		if _, _, _, err := l.Login(ctx, c[0], c[1]); err != ErrKredensial {
			t.Errorf("login %v harus ErrKredensial, got %v", c, err)
		}
	}
}

func TestLoginTerkunciSetelahGagalBeruntun(t *testing.T) {
	l, _, waktu := siapkan(t)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		_, _, _, _ = l.Login(ctx, "rina.kasir", "salah")
	}
	// Sandi benar pun ditolak selama terkunci.
	_, _, _, err := l.Login(ctx, "rina.kasir", "rina.kasir-sandi")
	if _, ok := err.(*TerkunciError); !ok {
		t.Fatalf("harus terkunci, got %v", err)
	}
	*waktu = waktu.Add(16 * time.Minute)
	if _, _, _, err := l.Login(ctx, "rina.kasir", "rina.kasir-sandi"); err != nil {
		t.Fatalf("setelah kunci habis harus bisa login: %v", err)
	}
}

func TestAutentikasiMembacaUlangPenggunaDariStore(t *testing.T) {
	l, st, _ := siapkan(t)
	ctx := context.Background()
	tok, _, _, _ := l.Login(ctx, "rina.kasir", "rina.kasir-sandi")
	if _, err := l.Autentikasi(ctx, tok); err != nil {
		t.Fatal(err)
	}
	st.data[1].Aktif = false
	if _, err := l.Autentikasi(ctx, tok); err != ErrTokenInvalid {
		t.Errorf("akun dinonaktifkan harus langsung ditolak, got %v", err)
	}
	st.data[1].Aktif = true
	st.data[1].Peran = PeranOwner
	u, _ := l.Autentikasi(ctx, tok)
	if u.Peran != PeranOwner {
		t.Error("peran harus mengikuti Store, bukan token")
	}
	delete(st.data, 1)
	if _, err := l.Autentikasi(ctx, tok); err != ErrTokenInvalid {
		t.Errorf("pengguna terhapus harus invalid, got %v", err)
	}
}

func TestVerifikasiSupervisor(t *testing.T) {
	l, st, _ := siapkan(t)
	ctx := context.Background()
	kasir := st.data[1]
	if s, err := l.VerifikasiSupervisor(ctx, kasir, "budi.kepalatoko", "123456"); err != nil || s.ID != 2 {
		t.Fatalf("PIN kepala toko cabang sama harus lolos: %v", err)
	}
	cases := []struct{ nama, pin string }{
		{"budi.kepalatoko", "000000"}, // PIN salah
		{"sari.kepalatoko", "654321"}, // kepala toko cabang lain
		{"rina.kasir", "123456"},      // bukan supervisor
		{"tidak.ada", "123456"},       // tidak ada
		{"wati.owner", "123456"},      // owner tanpa PIN
	}
	for _, c := range cases {
		if _, err := l.VerifikasiSupervisor(ctx, kasir, c.nama, c.pin); err != ErrKredensial {
			t.Errorf("%v harus ErrKredensial, got %v", c, err)
		}
	}
	// Tidak boleh menyetujui permintaan sendiri.
	kepala := st.data[2]
	if _, err := l.VerifikasiSupervisor(ctx, kepala, "budi.kepalatoko", "123456"); err != ErrKredensial {
		t.Errorf("supervisor = peminta harus ditolak, got %v", err)
	}
	// Owner dengan PIN boleh di cabang mana pun.
	st.data[4].PinHash, _ = l.HashSandi("999999")
	if s, err := l.VerifikasiSupervisor(ctx, kasir, "wati.owner", "999999"); err != nil || s.ID != 4 {
		t.Errorf("owner ber-PIN harus lolos: %v", err)
	}
	// Supervisor nonaktif.
	st.data[2].Aktif = false
	if _, err := l.VerifikasiSupervisor(ctx, kasir, "budi.kepalatoko", "123456"); err != ErrKredensial {
		t.Errorf("supervisor nonaktif harus ditolak, got %v", err)
	}
	if _, err := l.VerifikasiSupervisor(ctx, nil, "wati.owner", "999999"); err != ErrKredensial {
		t.Errorf("peminta nil harus ditolak, got %v", err)
	}
}

func TestPINDikunciSetelahGagalBeruntun(t *testing.T) {
	l, st, _ := siapkan(t)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		_, _ = l.VerifikasiSupervisor(ctx, st.data[1], "budi.kepalatoko", "000000")
	}
	_, err := l.VerifikasiSupervisor(ctx, st.data[1], "budi.kepalatoko", "123456")
	if _, ok := err.(*TerkunciError); !ok {
		t.Fatalf("PIN harus terkunci, got %v", err)
	}
}

func handlerUji() func(l *Layanan) http.Handler {
	return func(l *Layanan) http.Handler {
		mux := http.NewServeMux()
		l.Daftarkan(mux)
		ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
		mux.Handle("POST /api/stok/masuk", l.Wajib(IzinStokMasuk, ok))
		mux.Handle("POST /api/transaksi", l.Wajib(IzinTransaksiJual, ok))
		mux.Handle("GET /api/laporan/omzet", l.Wajib(IzinLaporanOmzet, ok))
		return mux
	}
}

func panggil(h http.Handler, metode, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(metode, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestEndpointHakAkses(t *testing.T) {
	l, _, _ := siapkan(t)
	h := handlerUji()(l)
	login := func(nama string) string {
		w := panggil(h, "POST", "/api/login", "", `{"nama_pengguna":"`+nama+`","kata_sandi":"`+nama+`-sandi"}`)
		if w.Code != 200 {
			t.Fatalf("login %s: %d %s", nama, w.Code, w.Body)
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Error("respons login harus no-store")
		}
		var resp struct{ Token string }
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		if resp.Token == "" {
			t.Fatal("token kosong")
		}
		return resp.Token
	}
	kasir, kepala, owner := login("rina.kasir"), login("budi.kepalatoko"), login("wati.owner")

	tabel := []struct {
		metode, path, token string
		want                int
	}{
		{"POST", "/api/transaksi", "", 401},
		{"POST", "/api/transaksi", "ngawur", 401},
		{"POST", "/api/transaksi", kasir, 204},
		{"POST", "/api/transaksi", kepala, 403},
		{"POST", "/api/stok/masuk", kasir, 403},
		{"POST", "/api/stok/masuk", kepala, 204},
		{"POST", "/api/stok/masuk", owner, 403},
		{"GET", "/api/laporan/omzet", kasir, 403},
		{"GET", "/api/laporan/omzet", kepala, 403},
		{"GET", "/api/laporan/omzet", owner, 204},
		{"GET", "/api/me", kasir, 200},
		{"GET", "/api/me", "", 401},
	}
	for _, c := range tabel {
		if w := panggil(h, c.metode, c.path, c.token, ""); w.Code != c.want {
			t.Errorf("%s %s: got %d, want %d", c.metode, c.path, w.Code, c.want)
		}
	}
}

func TestLoginHTTPKesalahan(t *testing.T) {
	l, _, _ := siapkan(t)
	h := handlerUji()(l)
	if w := panggil(h, "POST", "/api/login", "", `{"nama_pengguna":"rina.kasir"}`); w.Code != 400 {
		t.Errorf("tanpa sandi: %d", w.Code)
	}
	if w := panggil(h, "POST", "/api/login", "", `bukan json`); w.Code != 400 {
		t.Errorf("json cacat: %d", w.Code)
	}
	if w := panggil(h, "POST", "/api/login", "", `{"nama_pengguna":"rina.kasir","kata_sandi":"salah"}`); w.Code != 401 {
		t.Errorf("sandi salah: %d", w.Code)
	}
	var w *httptest.ResponseRecorder
	for i := 0; i < 5; i++ {
		w = panggil(h, "POST", "/api/login", "", `{"nama_pengguna":"rina.kasir","kata_sandi":"salah"}`)
	}
	if w = panggil(h, "POST", "/api/login", "", `{"nama_pengguna":"rina.kasir","kata_sandi":"rina.kasir-sandi"}`); w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Errorf("terkunci: %d retry-after=%q", w.Code, w.Header().Get("Retry-After"))
	}
}

func TestMeTidakMembocorkanHash(t *testing.T) {
	l, _, _ := siapkan(t)
	h := handlerUji()(l)
	w := panggil(h, "POST", "/api/login", "", `{"nama_pengguna":"budi.kepalatoko","kata_sandi":"budi.kepalatoko-sandi"}`)
	if strings.Contains(w.Body.String(), "pbkdf2") || strings.Contains(w.Body.String(), "hash") {
		t.Errorf("respons membocorkan hash: %s", w.Body)
	}
}
