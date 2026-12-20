package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var (
	// ErrKredensial sengaja generik: tidak membedakan akun tak ada, nonaktif, atau sandi/PIN salah.
	ErrKredensial = errors.New("nama pengguna atau kata sandi salah")
	// ErrTidakDitemukan dikembalikan Store bila pengguna tidak ada.
	ErrTidakDitemukan = errors.New("auth: pengguna tidak ditemukan")
	// ErrSibuk dikembalikan bila semua slot hashing terpakai (perlindungan CPU).
	ErrSibuk = errors.New("auth: server sedang sibuk, coba lagi sebentar")
)

// Panjang nama_pengguna mengikuti constraint skema (3-50 karakter).
const (
	minNama = 3
	maxNama = 50
)

func namaValid(nama string) bool {
	n := utf8.RuneCountInString(nama)
	return n >= minNama && n <= maxNama
}

// TerkunciError dikembalikan saat terlalu banyak percobaan gagal.
type TerkunciError struct{ Sisa time.Duration }

func (e *TerkunciError) Error() string {
	return fmt.Sprintf("terlalu banyak percobaan gagal, coba lagi dalam %d detik", int(e.Sisa.Seconds())+1)
}

// Store adalah akses baca ke tabel pengguna. Implementasi harus mengembalikan
// ErrTidakDitemukan (boleh dibungkus) bila baris tidak ada.
type Store interface {
	PenggunaByNama(ctx context.Context, namaPengguna string) (*Pengguna, error)
	PenggunaByID(ctx context.Context, id int64) (*Pengguna, error)
}

// Konfigurasi Layanan; nilai nol memakai bawaan.
type Opsi struct {
	TTLToken    time.Duration              // bawaan 12 jam (satu shift)
	MaksGagal   int                        // percobaan gagal per akun sebelum dikunci, bawaan 5
	MaksGagalIP int                        // percobaan login gagal per IP sebelum dikunci, bawaan 20
	DurasiKunci time.Duration              // bawaan 15 menit
	Iterasi     int                        // iterasi PBKDF2, bawaan 600000
	HashParalel int                        // batas hashing PBKDF2 serentak, bawaan jumlah CPU
	IPKlien     func(*http.Request) string // bawaan: host dari RemoteAddr
}

type Layanan struct {
	store      Store
	penanda    *Penanda
	pengacak   Pengacak
	ttl        time.Duration
	batas      *pembatas // per akun (login) dan per pasangan peminta+supervisor (PIN)
	batasPIN   *pembatas // per akun supervisor, lintas peminta
	batasIP    *pembatas // percobaan login gagal per IP
	ipKlien    func(*http.Request) string
	sem        chan struct{} // membatasi PBKDF2 serentak agar tidak menghabiskan CPU
	tungguHash time.Duration
	hashPalsu  string // dibandingkan saat akun tidak ada agar waktu respons tidak membocorkan keberadaan akun
	now        func() time.Time
}

func NewLayanan(store Store, penanda *Penanda, o Opsi) (*Layanan, error) {
	if o.TTLToken <= 0 {
		o.TTLToken = 12 * time.Hour
	}
	if o.MaksGagal <= 0 {
		o.MaksGagal = 5
	}
	if o.MaksGagalIP <= 0 {
		o.MaksGagalIP = 20
	}
	if o.DurasiKunci <= 0 {
		o.DurasiKunci = 15 * time.Minute
	}
	if o.HashParalel <= 0 {
		o.HashParalel = runtime.NumCPU()
	}
	if o.IPKlien == nil {
		o.IPKlien = ipDariRemoteAddr
	}
	p := Pengacak{Iterasi: o.Iterasi}
	// Hash palsu dibuat dari rahasia acak yang dibuang, sehingga tidak ada masukan yang bisa cocok.
	acak := make([]byte, 32)
	if _, err := rand.Read(acak); err != nil {
		return nil, fmt.Errorf("membuat hash palsu: %w", err)
	}
	palsu, err := p.Hash(hex.EncodeToString(acak))
	if err != nil {
		return nil, err
	}
	l := &Layanan{
		store: store, penanda: penanda, pengacak: p, ttl: o.TTLToken, hashPalsu: palsu,
		ipKlien: o.IPKlien, sem: make(chan struct{}, o.HashParalel), tungguHash: 3 * time.Second, now: time.Now,
	}
	jam := func() time.Time { return l.now() }
	l.batas = newPembatas(o.MaksGagal, o.DurasiKunci, jam)
	l.batasPIN = newPembatas(o.MaksGagal*5, o.DurasiKunci, jam)
	l.batasIP = newPembatas(o.MaksGagalIP, o.DurasiKunci, jam)
	return l, nil
}

func ipDariRemoteAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// IPDariXForwardedFor memakai entri TERAKHIR X-Forwarded-For (yang ditambahkan oleh satu reverse
// proxy tepercaya; entri sebelumnya bisa dipalsukan klien). Bila header kosong/bukan IP, kembali
// ke alamat koneksi. Pakai hanya bila server memang di belakang proxy tersebut.
func IPDariXForwardedFor(r *http.Request) string {
	xff := r.Header.Get("X-Forwarded-For")
	if xff != "" {
		akhir := strings.TrimSpace(xff[strings.LastIndexByte(xff, ',')+1:])
		if ip := net.ParseIP(akhir); ip != nil {
			return ip.String()
		}
	}
	return ipDariRemoteAddr(r)
}

// HashSandi membuat hash kata sandi/PIN dengan pengaturan layanan ini (untuk pembuatan akun).
func (l *Layanan) HashSandi(rahasia string) (string, error) { return l.pengacak.Hash(rahasia) }

// cocok menjalankan Cocok di bawah batas konkurensi; ErrSibuk bila slot tidak kunjung kosong.
func (l *Layanan) cocok(ctx context.Context, hash, rahasia string) (bool, error) {
	ctx, batal := context.WithTimeout(ctx, l.tungguHash)
	defer batal()
	select {
	case l.sem <- struct{}{}:
		defer func() { <-l.sem }()
	case <-ctx.Done():
		return false, ErrSibuk
	}
	return Cocok(hash, rahasia), nil
}

// Login memeriksa kata sandi dan menerbitkan token sesi. Nama pengguna harus mengikuti
// aturan skema (3-50 karakter) dan dicocokkan persis (case-sensitive, seperti kolom UNIQUE).
func (l *Layanan) Login(ctx context.Context, nama, sandi string) (string, time.Time, *Pengguna, error) {
	if !namaValid(nama) {
		return "", time.Time{}, nil, ErrKredensial
	}
	kunci := "login:" + nama
	if sisa := l.batas.sisaKunci(kunci); sisa > 0 {
		return "", time.Time{}, nil, &TerkunciError{Sisa: sisa}
	}
	u, err := l.store.PenggunaByNama(ctx, nama)
	if err != nil && !errors.Is(err, ErrTidakDitemukan) {
		return "", time.Time{}, nil, err
	}
	ada := err == nil && u != nil
	hash := l.hashPalsu
	if ada {
		hash = u.KataSandiHash
	}
	cocok, err := l.cocok(ctx, hash, sandi)
	if err != nil {
		return "", time.Time{}, nil, err
	}
	if !ada || !cocok || !u.Aktif || !u.Peran.Valid() {
		l.batas.catatGagal(kunci)
		return "", time.Time{}, nil, ErrKredensial
	}
	l.batas.reset(kunci)
	token, exp := l.penanda.Buat(u.ID, l.ttl)
	return token, exp, u, nil
}

// Autentikasi mengubah token menjadi pengguna aktif dengan data terbaru dari Store.
func (l *Layanan) Autentikasi(ctx context.Context, token string) (*Pengguna, error) {
	id, err := l.penanda.Verifikasi(token)
	if err != nil {
		return nil, err
	}
	u, err := l.store.PenggunaByID(ctx, id)
	if err != nil {
		if errors.Is(err, ErrTidakDitemukan) {
			return nil, ErrTokenInvalid
		}
		return nil, err
	}
	if u == nil || !u.Aktif || !u.Peran.Valid() {
		return nil, ErrTokenInvalid
	}
	return u, nil
}

// VerifikasiSupervisor memeriksa PIN supervisor untuk approval void/refund yang diajukan peminta.
// Supervisor harus aktif, berperan Kepala Toko di cabang yang sama dengan peminta (atau Owner),
// punya PIN, dan bukan peminta sendiri. Gagal apa pun menghasilkan ErrKredensial.
//
// Percobaan gagal dihitung per pasangan peminta+supervisor (batas ketat) dan per akun supervisor
// lintas peminta (batas longgar), sehingga satu kasir tidak bisa mengunci approval untuk semua
// kasir lain, tetapi tebakan PIN dari banyak akun tetap dibatasi.
func (l *Layanan) VerifikasiSupervisor(ctx context.Context, peminta *Pengguna, namaSupervisor, pin string) (*Pengguna, error) {
	if peminta == nil || (!peminta.Boleh(IzinPembatalanAjukan) && !peminta.Boleh(IzinPembatalanSetujui)) || !namaValid(namaSupervisor) {
		return nil, ErrKredensial
	}
	kunciPasangan := fmt.Sprintf("pin:%d:%s", peminta.ID, namaSupervisor)
	kunciAkun := "pin-akun:" + namaSupervisor
	if sisa := l.batas.sisaKunci(kunciPasangan); sisa > 0 {
		return nil, &TerkunciError{Sisa: sisa}
	}
	if sisa := l.batasPIN.sisaKunci(kunciAkun); sisa > 0 {
		return nil, &TerkunciError{Sisa: sisa}
	}
	s, err := l.store.PenggunaByNama(ctx, namaSupervisor)
	if err != nil && !errors.Is(err, ErrTidakDitemukan) {
		return nil, err
	}
	// Hash palsu hanya untuk menyamakan waktu; hasilnya tidak pernah dipakai bila akun/PIN tidak ada.
	adaPIN := err == nil && s != nil && s.PinHash != ""
	hash := l.hashPalsu
	if adaPIN {
		hash = s.PinHash
	}
	cocok, err := l.cocok(ctx, hash, pin)
	if err != nil {
		return nil, err
	}
	if !adaPIN || !cocok || !l.supervisorSah(peminta, s) {
		l.batas.catatGagal(kunciPasangan)
		l.batasPIN.catatGagal(kunciAkun)
		return nil, ErrKredensial
	}
	l.batas.reset(kunciPasangan)
	l.batasPIN.reset(kunciAkun)
	return s, nil
}

func (l *Layanan) supervisorSah(peminta, s *Pengguna) bool {
	if !s.Aktif || s.ID == peminta.ID || !s.Boleh(IzinPembatalanSetujui) {
		return false
	}
	if s.Peran == PeranOwner {
		return true
	}
	return peminta.CabangID != nil && s.BolehCabang(*peminta.CabangID)
}

// pembatas membatasi percobaan gagal beruntun per kunci dalam memori proses (hilang saat restart
// dan tidak dibagi antar instance). Jumlah entri dibatasi keras agar memori tidak bisa dibengkakkan.
type pembatas struct {
	mu        sync.Mutex
	maks      int
	kunci     time.Duration
	kapasitas int
	now       func() time.Time
	entri     map[string]*entriGagal
}

type entriGagal struct {
	gagal    int
	sampai   time.Time // terkunci sampai waktu ini
	terakhir time.Time
}

const kapasitasPembatas = 10000

func newPembatas(maks int, kunci time.Duration, now func() time.Time) *pembatas {
	return &pembatas{maks: maks, kunci: kunci, kapasitas: kapasitasPembatas, now: now, entri: map[string]*entriGagal{}}
}

func (b *pembatas) sisaKunci(k string) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e, ok := b.entri[k]; ok {
		if sisa := e.sampai.Sub(b.now()); sisa > 0 {
			return sisa
		}
	}
	return 0
}

func (b *pembatas) catatGagal(k string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	e, ok := b.entri[k]
	if !ok {
		if len(b.entri) >= b.kapasitas {
			b.bersihkan(now)
		}
		if len(b.entri) >= b.kapasitas && !b.buangSatuTakTerkunci(now) {
			return // semua slot berisi kunci aktif; tidak ada ruang untuk kunci baru
		}
		e = &entriGagal{}
		b.entri[k] = e
	} else if now.Sub(e.terakhir) > b.kunci {
		e.gagal = 0
	}
	e.terakhir = now
	e.gagal++
	if e.gagal >= b.maks {
		e.sampai = now.Add(b.kunci)
		e.gagal = 0
	}
}

// bersihkan membuang entri yang sudah kedaluwarsa.
func (b *pembatas) bersihkan(now time.Time) {
	for key, e := range b.entri {
		if !now.Before(e.sampai) && now.Sub(e.terakhir) > b.kunci {
			delete(b.entri, key)
		}
	}
}

// buangSatuTakTerkunci membuang satu entri yang tidak sedang mengunci, dipilih yang hitungan
// gagalnya paling kecil (agar hitungan akun yang sedang diserang paling akhir terbuang);
// false bila semuanya terkunci.
func (b *pembatas) buangSatuTakTerkunci(now time.Time) bool {
	var (
		kunciBuang string
		ketemu     bool
		terkecil   int
	)
	for key, e := range b.entri {
		if now.Before(e.sampai) {
			continue
		}
		if !ketemu || e.gagal < terkecil {
			kunciBuang, terkecil, ketemu = key, e.gagal, true
		}
	}
	if ketemu {
		delete(b.entri, kunciBuang)
	}
	return ketemu
}

func (b *pembatas) reset(k string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.entri, k)
}
