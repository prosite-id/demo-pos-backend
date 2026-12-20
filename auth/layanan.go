package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

var (
	// ErrKredensial sengaja generik: tidak membedakan akun tak ada, nonaktif, atau sandi/PIN salah.
	ErrKredensial = errors.New("nama pengguna atau kata sandi salah")
	// ErrTidakDitemukan dikembalikan Store bila pengguna tidak ada.
	ErrTidakDitemukan = errors.New("auth: pengguna tidak ditemukan")
)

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
	TTLToken    time.Duration // bawaan 12 jam (satu shift)
	MaksGagal   int           // percobaan gagal sebelum dikunci, bawaan 5
	DurasiKunci time.Duration // bawaan 15 menit
	Iterasi     int           // iterasi PBKDF2, bawaan 600000
}

type Layanan struct {
	store     Store
	penanda   *Penanda
	pengacak  Pengacak
	ttl       time.Duration
	batas     *pembatas
	hashPalsu string // dibandingkan saat akun tidak ada agar waktu respons tidak membocorkan keberadaan akun
	now       func() time.Time
}

func NewLayanan(store Store, penanda *Penanda, o Opsi) (*Layanan, error) {
	if o.TTLToken <= 0 {
		o.TTLToken = 12 * time.Hour
	}
	if o.MaksGagal <= 0 {
		o.MaksGagal = 5
	}
	if o.DurasiKunci <= 0 {
		o.DurasiKunci = 15 * time.Minute
	}
	p := Pengacak{Iterasi: o.Iterasi}
	palsu, err := p.Hash("hash-palsu")
	if err != nil {
		return nil, err
	}
	l := &Layanan{store: store, penanda: penanda, pengacak: p, ttl: o.TTLToken, hashPalsu: palsu, now: time.Now}
	l.batas = newPembatas(o.MaksGagal, o.DurasiKunci, func() time.Time { return l.now() })
	return l, nil
}

// HashSandi membuat hash kata sandi/PIN dengan pengaturan layanan ini (untuk pembuatan akun).
func (l *Layanan) HashSandi(rahasia string) (string, error) { return l.pengacak.Hash(rahasia) }

// Login memeriksa kata sandi dan menerbitkan token sesi.
func (l *Layanan) Login(ctx context.Context, nama, sandi string) (string, time.Time, *Pengguna, error) {
	kunci := "login:" + strings.ToLower(nama)
	if sisa := l.batas.sisaKunci(kunci); sisa > 0 {
		return "", time.Time{}, nil, &TerkunciError{Sisa: sisa}
	}
	u, err := l.store.PenggunaByNama(ctx, nama)
	hash := l.hashPalsu
	ada := err == nil && u != nil
	if err != nil && !errors.Is(err, ErrTidakDitemukan) {
		return "", time.Time{}, nil, err
	}
	if ada {
		hash = u.KataSandiHash
	}
	cocok := Cocok(hash, sandi)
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
// punya PIN, dan bukan peminta sendiri. Gagal apa pun menghasilkan ErrKredensial; percobaan gagal
// dihitung per akun supervisor dan memicu penguncian.
func (l *Layanan) VerifikasiSupervisor(ctx context.Context, peminta *Pengguna, namaSupervisor, pin string) (*Pengguna, error) {
	if peminta == nil || (!peminta.Boleh(IzinPembatalanAjukan) && !peminta.Boleh(IzinPembatalanSetujui)) {
		return nil, ErrKredensial
	}
	kunci := "pin:" + strings.ToLower(namaSupervisor)
	if sisa := l.batas.sisaKunci(kunci); sisa > 0 {
		return nil, &TerkunciError{Sisa: sisa}
	}
	s, err := l.store.PenggunaByNama(ctx, namaSupervisor)
	if err != nil && !errors.Is(err, ErrTidakDitemukan) {
		return nil, err
	}
	hash := l.hashPalsu
	if err == nil && s != nil && s.PinHash != "" {
		hash = s.PinHash
	}
	cocok := Cocok(hash, pin)
	if err != nil || s == nil || !cocok || !l.supervisorSah(peminta, s) {
		l.batas.catatGagal(kunci)
		return nil, ErrKredensial
	}
	l.batas.reset(kunci)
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

// pembatas membatasi percobaan gagal beruntun per kunci (akun) dalam memori proses.
type pembatas struct {
	mu    sync.Mutex
	maks  int
	kunci time.Duration
	now   func() time.Time
	entri map[string]*entriGagal
}

type entriGagal struct {
	gagal    int
	sampai   time.Time // terkunci sampai waktu ini
	terakhir time.Time
}

const batasEntri = 10000

func newPembatas(maks int, kunci time.Duration, now func() time.Time) *pembatas {
	return &pembatas{maks: maks, kunci: kunci, now: now, entri: map[string]*entriGagal{}}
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
	if len(b.entri) >= batasEntri {
		for key, e := range b.entri {
			if !now.Before(e.sampai) && now.Sub(e.terakhir) > b.kunci {
				delete(b.entri, key)
			}
		}
	}
	e, ok := b.entri[k]
	if !ok || now.Sub(e.terakhir) > b.kunci {
		e = &entriGagal{}
		b.entri[k] = e
	}
	e.terakhir = now
	e.gagal++
	if e.gagal >= b.maks {
		e.sampai = now.Add(b.kunci)
		e.gagal = 0
	}
}

func (b *pembatas) reset(k string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.entri, k)
}
