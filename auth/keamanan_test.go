package auth

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestSupervisorTanpaPINTidakBisaDilewatiDenganHashPalsu(t *testing.T) {
	l, st, _ := siapkan(t)
	ctx := context.Background()
	// Owner (id 4) dan kepala toko tanpa PIN: tidak boleh lolos dengan PIN apa pun, termasuk
	// string yang dulu dipakai untuk hash palsu.
	st.data[6] = &Pengguna{ID: 6, NamaPengguna: "tanpa.pin", NamaLengkap: "x", Peran: PeranKepalaToko, CabangID: ptr(1), Aktif: true}
	for _, nama := range []string{"wati.owner", "tanpa.pin"} {
		for _, pin := range []string{"hash-palsu", "", "123456"} {
			if _, err := l.VerifikasiSupervisor(ctx, st.data[1], nama, pin); err != ErrKredensial {
				t.Errorf("%s dengan PIN %q harus ditolak, got %v", nama, pin, err)
			}
		}
	}
	// Hash palsu juga tidak boleh cocok dengan rahasia yang bisa ditebak.
	if Cocok(l.hashPalsu, "hash-palsu") {
		t.Error("hash palsu tidak boleh cocok dengan string konstan")
	}
}

func TestNamaPenggunaDiLuarAturanSkemaDitolakTanpaJejak(t *testing.T) {
	l, st, _ := siapkan(t)
	ctx := context.Background()
	for _, nama := range []string{"", "ab", strings.Repeat("a", 51), strings.Repeat("a", 4096)} {
		if _, _, _, err := l.Login(ctx, nama, "x"); err != ErrKredensial {
			t.Errorf("login nama %d karakter harus ErrKredensial, got %v", len(nama), err)
		}
		if _, err := l.VerifikasiSupervisor(ctx, st.data[1], nama, "123456"); err != ErrKredensial {
			t.Errorf("supervisor nama %d karakter harus ErrKredensial, got %v", len(nama), err)
		}
	}
	if n := len(l.batas.entri) + len(l.batasPIN.entri); n != 0 {
		t.Errorf("nama tidak valid tidak boleh mengisi pembatas, entri = %d", n)
	}
}

func TestPembatasKapasitasKeras(t *testing.T) {
	waktu := time.Date(2026, 1, 5, 8, 0, 0, 0, time.UTC)
	b := newPembatas(5, 15*time.Minute, func() time.Time { return waktu })
	b.kapasitas = 100
	for i := 0; i < 1000; i++ {
		b.catatGagal(fmt.Sprintf("u%d", i))
		if len(b.entri) > 100 {
			t.Fatalf("entri melewati kapasitas: %d", len(b.entri))
		}
	}
	// Bila semua slot berisi kunci yang sedang terkunci, kunci baru diabaikan, kapasitas tetap.
	b = newPembatas(1, 15*time.Minute, func() time.Time { return waktu })
	b.kapasitas = 3
	for i := 0; i < 10; i++ {
		b.catatGagal(fmt.Sprintf("k%d", i))
	}
	if len(b.entri) != 3 {
		t.Errorf("entri = %d, want 3", len(b.entri))
	}
	for _, k := range []string{"k0", "k1", "k2"} {
		if b.sisaKunci(k) <= 0 {
			t.Errorf("%s seharusnya tetap terkunci", k)
		}
	}
}

func TestNamaCaseSensitifTidakBerbagiPenguncian(t *testing.T) {
	l, st, _ := siapkan(t)
	ctx := context.Background()
	st.data[7] = &Pengguna{ID: 7, NamaPengguna: "Rina.Kasir", NamaLengkap: "x", Peran: PeranKasir, CabangID: ptr(1), Aktif: true}
	st.data[7].KataSandiHash, _ = l.HashSandi("sandi-lain")
	for i := 0; i < 5; i++ {
		_, _, _, _ = l.Login(ctx, "rina.kasir", "salah")
	}
	if _, _, _, err := l.Login(ctx, "Rina.Kasir", "sandi-lain"); err != nil {
		t.Errorf("akun berbeda huruf besar tidak boleh ikut terkunci: %v", err)
	}
}

func TestPINKunciPerPasanganPemintaDanBatasPerAkun(t *testing.T) {
	l, st, _ := siapkan(t)
	ctx := context.Background()
	// Kasir lain (id 8) di cabang yang sama.
	st.data[8] = &Pengguna{ID: 8, NamaPengguna: "kasir.dua", NamaLengkap: "x", Peran: PeranKasir, CabangID: ptr(1), Aktif: true}
	for i := 0; i < 5; i++ {
		_, _ = l.VerifikasiSupervisor(ctx, st.data[1], "budi.kepalatoko", "000000")
	}
	if _, err := l.VerifikasiSupervisor(ctx, st.data[1], "budi.kepalatoko", "123456"); !errors.As(err, new(*TerkunciError)) {
		t.Fatalf("kasir 1 harus terkunci, got %v", err)
	}
	// Kasir lain tetap bisa meminta approval.
	if _, err := l.VerifikasiSupervisor(ctx, st.data[8], "budi.kepalatoko", "123456"); err != nil {
		t.Errorf("kasir lain tidak boleh ikut terkunci: %v", err)
	}
	// Tebakan dari banyak kasir tetap dibatasi per akun supervisor (5*5 = 25 gagal).
	for id := int64(100); id < 130; id++ {
		st.data[id] = &Pengguna{ID: id, NamaPengguna: fmt.Sprintf("kasir.%d", id), NamaLengkap: "x", Peran: PeranKasir, CabangID: ptr(1), Aktif: true}
	}
	var terkunci bool
	for id := int64(100); id < 130; id++ {
		_, err := l.VerifikasiSupervisor(ctx, st.data[id], "sari.kepalatoko", "000000")
		if errors.As(err, new(*TerkunciError)) {
			terkunci = true
			break
		}
	}
	if !terkunci {
		t.Error("akun supervisor harus terkunci setelah tebakan dari banyak peminta")
	}
}

func TestBatasHashingSerentak(t *testing.T) {
	l, _, _ := siapkan(t)
	l.tungguHash = 10 * time.Millisecond
	for i := 0; i < cap(l.sem); i++ {
		l.sem <- struct{}{}
	}
	if _, _, _, err := l.Login(context.Background(), "rina.kasir", "rina.kasir-sandi"); err != ErrSibuk {
		t.Fatalf("semua slot terpakai harus ErrSibuk, got %v", err)
	}
	h := handlerUji()(l)
	if w := panggil(h, "POST", "/api/login", "", `{"nama_pengguna":"rina.kasir","kata_sandi":"x"}`); w.Code != 503 || w.Header().Get("Retry-After") == "" {
		t.Errorf("harus 503 dengan Retry-After, got %d", w.Code)
	}
	for i := 0; i < cap(l.sem); i++ {
		<-l.sem
	}
	if _, _, _, err := l.Login(context.Background(), "rina.kasir", "rina.kasir-sandi"); err != nil {
		t.Errorf("setelah slot kosong harus bisa login: %v", err)
	}
}

func TestLoginDibatasiPerIPMeskiNamaSelaluBaru(t *testing.T) {
	l, _, _ := siapkan(t)
	h := handlerUji()(l)
	kirim := func(nama, addr string) int {
		r, _ := http.NewRequest("POST", "/api/login", strings.NewReader(`{"nama_pengguna":"`+nama+`","kata_sandi":"x"}`))
		r.RemoteAddr = addr
		w := &rekam{h: http.Header{}}
		h.ServeHTTP(w, r)
		return w.kode
	}
	for i := 0; i < 20; i++ {
		if c := kirim(fmt.Sprintf("acak.%d", i), "203.0.113.9:5000"); c != 401 {
			t.Fatalf("percobaan %d: %d", i, c)
		}
	}
	if c := kirim("acak.baru", "203.0.113.9:5001"); c != 429 {
		t.Errorf("IP yang sama (port beda) harus 429, got %d", c)
	}
	if c := kirim("acak.baru", "203.0.113.10:5000"); c != 401 {
		t.Errorf("IP lain tidak terpengaruh, got %d", c)
	}
}

type rekam struct {
	h    http.Header
	kode int
}

func (r *rekam) Header() http.Header         { return r.h }
func (r *rekam) Write(b []byte) (int, error) { return len(b), nil }
func (r *rekam) WriteHeader(c int)           { r.kode = c }

func TestWajibCabang(t *testing.T) {
	l, _, _ := siapkan(t)
	mux := http.NewServeMux()
	l.Daftarkan(mux)
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.Handle("POST /api/cabang/{id}/stok-masuk", l.WajibCabang(IzinStokMasuk, CabangPath("id"), ok))
	login := func(nama string) string {
		tok, _, _, err := l.Login(context.Background(), nama, nama+"-sandi")
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	kepala1, kepala2 := login("budi.kepalatoko"), login("sari.kepalatoko")
	tabel := []struct {
		path, token string
		want        int
	}{
		{"/api/cabang/1/stok-masuk", kepala1, 204},
		{"/api/cabang/2/stok-masuk", kepala1, 403}, // lintas cabang
		{"/api/cabang/2/stok-masuk", kepala2, 204},
		{"/api/cabang/abc/stok-masuk", kepala1, 400},
		{"/api/cabang/0/stok-masuk", kepala1, 400},
		{"/api/cabang/1/stok-masuk", "", 401},
	}
	for _, c := range tabel {
		if w := panggil(mux, "POST", c.path, c.token, ""); w.Code != c.want {
			t.Errorf("%s: got %d, want %d", c.path, w.Code, c.want)
		}
	}
	// Izin tetap diperiksa lebih dulu: kasir di cabangnya sendiri tidak boleh stok masuk.
	if w := panggil(mux, "POST", "/api/cabang/1/stok-masuk", login("rina.kasir"), ""); w.Code != 403 {
		t.Errorf("kasir harus 403, got %d", w.Code)
	}
}

// --- StoreSQL dengan driver palsu (tanpa database sungguhan) ---

type driverPalsu struct {
	baris map[string][]driver.Value
	query string
}

func (d *driverPalsu) Open(string) (driver.Conn, error) { return &koneksiPalsu{d}, nil }

type koneksiPalsu struct{ d *driverPalsu }

func (c *koneksiPalsu) Prepare(q string) (driver.Stmt, error) { return &stmtPalsu{c.d, q}, nil }
func (c *koneksiPalsu) Close() error                          { return nil }
func (c *koneksiPalsu) Begin() (driver.Tx, error)             { return nil, errors.New("tidak didukung") }

type stmtPalsu struct {
	d *driverPalsu
	q string
}

func (s *stmtPalsu) Close() error  { return nil }
func (s *stmtPalsu) NumInput() int { return 1 }
func (s *stmtPalsu) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("tidak didukung")
}
func (s *stmtPalsu) Query(args []driver.Value) (driver.Rows, error) {
	s.d.query = s.q
	return &barisPalsu{vals: s.d.baris[fmt.Sprint(args[0])]}, nil
}

type barisPalsu struct {
	vals  []driver.Value
	sudah bool
}

func (r *barisPalsu) Columns() []string {
	return []string{"id", "nama_pengguna", "nama_lengkap", "kata_sandi_hash", "pin_hash", "peran", "cabang_id", "aktif"}
}
func (r *barisPalsu) Close() error { return nil }
func (r *barisPalsu) Next(dest []driver.Value) error {
	if r.vals == nil || r.sudah {
		return io.EOF
	}
	r.sudah = true
	copy(dest, r.vals)
	return nil
}

func TestStoreSQL(t *testing.T) {
	d := &driverPalsu{baris: map[string][]driver.Value{
		"budi": {int64(2), "budi", "Budi", "h1", "p1", "kepala_toko", int64(1), true},
		"3":    {int64(3), "wati", "Wati", "h2", "", "owner", nil, false},
	}}
	sql.Register("authpalsu", d)
	db, err := sql.Open("authpalsu", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := StoreSQL{DB: db}
	ctx := context.Background()

	u, err := s.PenggunaByNama(ctx, "budi")
	if err != nil || u.ID != 2 || u.Peran != PeranKepalaToko || u.CabangID == nil || *u.CabangID != 1 || !u.Aktif || u.PinHash != "p1" {
		t.Fatalf("PenggunaByNama = %+v, %v", u, err)
	}
	if !strings.Contains(d.query, "FROM pengguna WHERE nama_pengguna = $1") {
		t.Errorf("query = %q", d.query)
	}
	o, err := s.PenggunaByID(ctx, 3)
	if err != nil || o.Peran != PeranOwner || o.CabangID != nil || o.Aktif || o.PinHash != "" {
		t.Fatalf("PenggunaByID = %+v, %v", o, err)
	}
	if !strings.Contains(d.query, "WHERE id = $1") {
		t.Errorf("query = %q", d.query)
	}
	if _, err := s.PenggunaByNama(ctx, "hantu"); !errors.Is(err, ErrTidakDitemukan) {
		t.Errorf("tidak ada harus ErrTidakDitemukan, got %v", err)
	}
}
