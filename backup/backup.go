// Package backup membuat cadangan database PostgreSQL secara berkala dengan pg_dump (format custom),
// menyimpannya sebagai berkas di direktori lokal, dan menghapus cadangan yang melewati masa retensi.
// Berkas dipulihkan dengan pg_restore (lihat docs/deployment.md).
package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// Bawaan bila variabel environment kosong.
	IntervalBawaan    = 24 * time.Hour
	RetensiHariBawaan = 14
	// IntervalMin mencegah salah konfigurasi yang membanjiri disk dengan cadangan.
	IntervalMin = time.Hour

	formatWaktu     = "20060102T150405Z"
	awalan          = "pos-"
	sufiks          = ".dump"
	sufiksSementara = ".tmp"
	batasTmpUsang   = 24 * time.Hour
	jedaUlang       = 15 * time.Minute
)

// Batas waktu satu pg_dump (BACKUP_TIMEOUT). Database besar yang dump-nya lebih lama perlu menaikkannya.
const (
	BatasBawaan = 30 * time.Minute
	BatasMin    = time.Minute
)

var polaBerkas = regexp.MustCompile(`^pos-(\d{8}T\d{6}Z)\.dump$`)

// Konfig adalah pengaturan cadangan (nama variabel environment ada di .env.example).
type Konfig struct {
	Dir         string        // BACKUP_DIR: direktori tujuan, dibuat dengan izin 0700 bila belum ada
	Interval    time.Duration // BACKUP_INTERVAL: jarak antar cadangan
	RetensiHari int           // BACKUP_RETENSI_HARI: cadangan lebih tua dari ini dihapus (yang terbaru selalu disimpan)
	DatabaseURL string        // DATABASE_URL, diteruskan ke pg_dump lewat environment (bukan argumen)
	PgDump      string        // lokasi pg_dump; kosong = "pg_dump" di PATH
	Batas       time.Duration // BACKUP_TIMEOUT: batas waktu satu pg_dump; 0 = BatasBawaan
}

// DariEnv membaca konfigurasi cadangan. DatabaseURL diisi pemanggil.
func DariEnv(getenv func(string) string) (Konfig, error) {
	k := Konfig{Dir: strings.TrimSpace(getenv("BACKUP_DIR")), Interval: IntervalBawaan, RetensiHari: RetensiHariBawaan, Batas: BatasBawaan}
	if k.Dir == "" {
		return k, errors.New("BACKUP_DIR wajib diisi")
	}
	if s := strings.TrimSpace(getenv("BACKUP_INTERVAL")); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			return k, fmt.Errorf("BACKUP_INTERVAL %q tidak valid (contoh: 24h)", s)
		}
		if d < IntervalMin {
			return k, fmt.Errorf("BACKUP_INTERVAL minimal %s", IntervalMin)
		}
		k.Interval = d
	}
	if s := strings.TrimSpace(getenv("BACKUP_TIMEOUT")); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			return k, fmt.Errorf("BACKUP_TIMEOUT %q tidak valid (contoh: 30m)", s)
		}
		if d < BatasMin {
			return k, fmt.Errorf("BACKUP_TIMEOUT minimal %s", BatasMin)
		}
		k.Batas = d
	}
	if s := strings.TrimSpace(getenv("BACKUP_RETENSI_HARI")); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return k, fmt.Errorf("BACKUP_RETENSI_HARI %q harus bilangan bulat >= 1", s)
		}
		k.RetensiHari = n
	}
	return k, nil
}

// Pendump menulis dump database ke berkas. dsn berisi rahasia: jangan dicatat ke log atau galat.
type Pendump func(ctx context.Context, dsn, berkas string) error

// Pencadang menjalankan cadangan sekali (Sekali) atau terus-menerus (Berkala).
type Pencadang struct {
	Konfig
	Dump      Pendump
	Sekarang  func() time.Time              // bawaan time.Now
	Log       func(format string, a ...any) // bawaan log.Printf
	JedaUlang time.Duration                 // jeda mencoba lagi setelah gagal; bawaan 15 menit
}

// Baru memastikan pg_dump tersedia, DATABASE_URL bisa diterjemahkan untuk pg_dump, dan direktori tujuan
// bisa ditulis, supaya salah konfigurasi gagal saat start dan bukan baru pada cadangan pertama.
// Parameter DSN yang tidak dipahami libpq (khusus pgx) diabaikan dan namanya dicatat ke log.
func Baru(k Konfig) (*Pencadang, error) {
	path := k.PgDump
	if path == "" {
		path = "pg_dump"
	}
	lokasi, err := exec.LookPath(path)
	if err != nil {
		return nil, fmt.Errorf("pg_dump tidak ditemukan (pasang klien PostgreSQL): %w", err)
	}
	if strings.TrimSpace(k.DatabaseURL) == "" {
		return nil, errors.New("DATABASE_URL wajib diisi untuk backup")
	}
	_, diabaikan, err := envDariDSN(k.DatabaseURL)
	if err != nil {
		return nil, err
	}
	p := &Pencadang{Konfig: k, Dump: pgDump(lokasi)}
	if len(diabaikan) > 0 {
		p.log("backup: parameter DATABASE_URL tidak diteruskan ke pg_dump (khusus aplikasi): %s", strings.Join(diabaikan, ", "))
	}
	if err := p.siapkanDir(); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *Pencadang) sekarang() time.Time {
	if p.Sekarang != nil {
		return p.Sekarang()
	}
	return time.Now()
}

func (p *Pencadang) log(format string, a ...any) {
	if p.Log != nil {
		p.Log(format, a...)
		return
	}
	log.Printf(format, a...)
}

func (p *Pencadang) siapkanDir() error {
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return fmt.Errorf("BACKUP_DIR: %w", err)
	}
	f, err := os.CreateTemp(p.Dir, ".uji-tulis-*")
	if err != nil {
		return fmt.Errorf("BACKUP_DIR tidak bisa ditulis: %w", err)
	}
	_ = f.Close()
	return os.Remove(f.Name())
}

// Sekali membuat satu cadangan, lalu menghapus cadangan yang kedaluwarsa. Berkas ditulis ke nama
// sementara dan baru di-rename setelah pg_dump sukses, sehingga cadangan setengah jadi tidak pernah
// tampak sebagai cadangan valid. Mengembalikan path berkas cadangan.
func (p *Pencadang) Sekali(ctx context.Context) (string, error) {
	if err := p.siapkanDir(); err != nil {
		return "", err
	}
	sekarang := p.sekarang().UTC()
	akhir := filepath.Join(p.Dir, awalan+sekarang.Format(formatWaktu)+sufiks)
	if _, err := os.Lstat(akhir); err == nil {
		return "", fmt.Errorf("cadangan %s sudah ada", filepath.Base(akhir))
	}
	sementara := akhir + sufiksSementara
	// Dibuat lebih dulu dengan izin 0600 (berisi data pengguna dan hash kata sandi); pg_dump menimpa isinya.
	f, err := os.OpenFile(sementara, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("membuat berkas cadangan: %w", err)
	}
	_ = f.Close()

	batas := p.Batas
	if batas <= 0 {
		batas = BatasBawaan
	}
	ctx, batal := context.WithTimeout(ctx, batas)
	defer batal()
	if err := p.Dump(ctx, p.DatabaseURL, sementara); err != nil {
		_ = os.Remove(sementara)
		return "", err
	}
	if st, err := os.Stat(sementara); err != nil || st.Size() == 0 {
		_ = os.Remove(sementara)
		return "", errors.New("pg_dump menghasilkan berkas kosong")
	}
	if err := os.Rename(sementara, akhir); err != nil {
		_ = os.Remove(sementara)
		return "", fmt.Errorf("menyimpan cadangan: %w", err)
	}
	if err := p.bersihkan(sekarang); err != nil {
		// Cadangan sudah berhasil; gagal membersihkan tidak boleh membuatnya tampak gagal.
		p.log("backup: gagal membersihkan cadangan lama: %v", err)
	}
	return akhir, nil
}

type berkasCadangan struct {
	nama  string
	waktu time.Time
}

func (p *Pencadang) daftar() ([]berkasCadangan, []os.DirEntry, error) {
	entri, err := os.ReadDir(p.Dir)
	if err != nil {
		return nil, nil, err
	}
	var out []berkasCadangan
	for _, e := range entri {
		m := polaBerkas.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			continue
		}
		t, err := time.Parse(formatWaktu, m[1])
		if err != nil {
			continue
		}
		out = append(out, berkasCadangan{e.Name(), t})
	}
	return out, entri, nil
}

// bersihkan menghapus cadangan lebih tua dari RetensiHari (kecuali yang terbaru) dan sisa berkas
// sementara yang usang. Hanya berkas dengan pola nama cadangan yang disentuh.
func (p *Pencadang) bersihkan(sekarang time.Time) error {
	ada, entri, err := p.daftar()
	if err != nil {
		return err
	}
	var terbaru time.Time
	for _, b := range ada {
		if b.waktu.After(terbaru) {
			terbaru = b.waktu
		}
	}
	batas := sekarang.Add(-time.Duration(p.RetensiHari) * 24 * time.Hour)
	var galat []error
	for _, b := range ada {
		if b.waktu.Equal(terbaru) || !b.waktu.Before(batas) {
			continue
		}
		if err := os.Remove(filepath.Join(p.Dir, b.nama)); err != nil {
			galat = append(galat, err)
		}
	}
	for _, e := range entri {
		if !strings.HasSuffix(e.Name(), sufiks+sufiksSementara) || !polaBerkas.MatchString(strings.TrimSuffix(e.Name(), sufiksSementara)) {
			continue
		}
		if info, err := e.Info(); err == nil && sekarang.Sub(info.ModTime()) > batasTmpUsang {
			if err := os.Remove(filepath.Join(p.Dir, e.Name())); err != nil {
				galat = append(galat, err)
			}
		}
	}
	return errors.Join(galat...)
}

// jedaAwal menghitung berapa lama menunggu sebelum cadangan pertama: tanpa cadangan atau yang terbaru
// sudah lewat Interval, langsung; selain itu sisa waktunya. Ini mencegah cadangan ganda tiap deploy/restart.
func (p *Pencadang) jedaAwal() time.Duration {
	ada, _, err := p.daftar()
	if err != nil || len(ada) == 0 {
		return 0
	}
	var terbaru time.Time
	for _, b := range ada {
		if b.waktu.After(terbaru) {
			terbaru = b.waktu
		}
	}
	if sisa := terbaru.Add(p.Interval).Sub(p.sekarang()); sisa > 0 {
		return sisa
	}
	return 0
}

// Berkala menjalankan cadangan setiap Interval sampai ctx dibatalkan. Kegagalan dicatat ke log dan
// dicoba lagi lebih cepat (maksimal JedaUlang), tidak menghentikan jadwal.
func (p *Pencadang) Berkala(ctx context.Context) error {
	ulang := p.JedaUlang
	if ulang <= 0 {
		ulang = jedaUlang
	}
	tunggu := p.jedaAwal()
	for {
		t := time.NewTimer(tunggu)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
		if berkas, err := p.Sekali(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			tunggu = min(p.Interval, ulang)
			p.log("backup: GAGAL: %v (coba lagi dalam %s)", err, tunggu)
		} else {
			tunggu = p.Interval
			p.log("backup: selesai: %s", berkas)
		}
	}
}

// envAnak menyusun environment proses pg_dump: hanya variabel dasar proses (PATH, HOME, LANG, dst.) dan
// variabel libpq (PG*, yang juga dibaca pgx sehingga dump terhubung seperti aplikasi), ditambah hasil
// terjemahan DSN yang menimpa duplikatnya. Rahasia aplikasi (AUTH_SECRET, DATABASE_URL, ...) tidak diteruskan.
func envAnak(environ, dariDSN []string) []string {
	var out []string
	for _, e := range environ {
		nama, _, _ := strings.Cut(e, "=")
		if strings.HasPrefix(nama, "PG") || strings.HasPrefix(nama, "LC_") {
			out = append(out, e)
			continue
		}
		switch nama {
		case "PATH", "HOME", "LANG", "LANGUAGE", "TMPDIR", "TZ":
			out = append(out, e)
		}
	}
	return append(out, dariDSN...)
}

// pgDump membuat Pendump yang menjalankan pg_dump. Kredensial dikirim lewat environment proses anak
// (bukan argumen) agar tidak terlihat di daftar proses.
func pgDump(path string) Pendump {
	return func(ctx context.Context, dsn, berkas string) error {
		env, _, err := envDariDSN(dsn)
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, path, "--format=custom", "--no-password", "--no-owner", "--no-acl", "--file="+berkas)
		cmd.Env = envAnak(os.Environ(), env)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			pesan := strings.TrimSpace(stderr.String())
			if len(pesan) > 2000 {
				pesan = pesan[:2000]
			}
			return fmt.Errorf("pg_dump: %w: %s", err, pesan)
		}
		return nil
	}
}
