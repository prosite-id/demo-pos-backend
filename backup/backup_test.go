package backup

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var waktuUji = time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)

func dumpSukses(isi string) Pendump {
	return func(_ context.Context, _, berkas string) error { return os.WriteFile(berkas, []byte(isi), 0o600) }
}

func pencadangUji(t *testing.T, dump Pendump) *Pencadang {
	t.Helper()
	return &Pencadang{
		Konfig:   Konfig{Dir: filepath.Join(t.TempDir(), "cadangan"), Interval: 24 * time.Hour, RetensiHari: 7, DatabaseURL: "postgres://u:rahasia@db/pos"},
		Dump:     dump,
		Sekarang: func() time.Time { return waktuUji },
		Log:      func(string, ...any) {},
	}
}

func namaDi(t *testing.T, dir string) []string {
	t.Helper()
	e, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, x := range e {
		out = append(out, x.Name())
	}
	return out
}

func TestDariEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	k, err := DariEnv(env(map[string]string{"BACKUP_DIR": "/data/backup"}))
	if err != nil || k.Dir != "/data/backup" || k.Interval != IntervalBawaan || k.RetensiHari != RetensiHariBawaan || k.Batas != BatasBawaan {
		t.Fatalf("bawaan salah: %+v %v", k, err)
	}
	k, err = DariEnv(env(map[string]string{"BACKUP_DIR": "/b", "BACKUP_INTERVAL": "6h", "BACKUP_RETENSI_HARI": "30", "BACKUP_TIMEOUT": "2h"}))
	if err != nil || k.Interval != 6*time.Hour || k.RetensiHari != 30 || k.Batas != 2*time.Hour {
		t.Fatalf("nilai kustom salah: %+v %v", k, err)
	}
	for nama, m := range map[string]map[string]string{
		"dir kosong":       {},
		"interval asing":   {"BACKUP_DIR": "/b", "BACKUP_INTERVAL": "sering"},
		"interval terlalu": {"BACKUP_DIR": "/b", "BACKUP_INTERVAL": "10s"},
		"retensi nol":      {"BACKUP_DIR": "/b", "BACKUP_RETENSI_HARI": "0"},
		"retensi huruf":    {"BACKUP_DIR": "/b", "BACKUP_RETENSI_HARI": "x"},
		"timeout asing":    {"BACKUP_DIR": "/b", "BACKUP_TIMEOUT": "lama"},
		"timeout terlalu":  {"BACKUP_DIR": "/b", "BACKUP_TIMEOUT": "5s"},
	} {
		if _, err := DariEnv(env(m)); err == nil {
			t.Errorf("%s: harus ditolak", nama)
		}
	}
}

func TestSekaliMenulisBerkasAtomikDenganIzinKetat(t *testing.T) {
	p := pencadangUji(t, dumpSukses("isi dump"))
	path, err := p.Sekali(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "pos-20261220T030000Z.dump" {
		t.Errorf("nama berkas: %s", path)
	}
	if got := namaDi(t, p.Dir); !slices.Equal(got, []string{"pos-20261220T030000Z.dump"}) {
		t.Errorf("isi direktori: %v (tidak boleh ada sisa .tmp)", got)
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(path)
		if st.Mode().Perm() != 0o600 {
			t.Errorf("izin berkas %v, want 0600", st.Mode().Perm())
		}
		sd, _ := os.Stat(p.Dir)
		if sd.Mode().Perm() != 0o700 {
			t.Errorf("izin direktori %v, want 0700", sd.Mode().Perm())
		}
	}
}

func TestSekaliGagalTidakMeninggalkanBerkasDanTidakMenghapusCadanganLama(t *testing.T) {
	p := pencadangUji(t, dumpSukses("x"))
	p.Sekarang = func() time.Time { return waktuUji.Add(-30 * 24 * time.Hour) }
	if _, err := p.Sekali(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.Sekarang = func() time.Time { return waktuUji }
	p.Dump = func(_ context.Context, _, berkas string) error {
		_ = os.WriteFile(berkas, []byte("setengah"), 0o600)
		return errors.New("koneksi putus")
	}
	if _, err := p.Sekali(context.Background()); err == nil || !strings.Contains(err.Error(), "koneksi putus") {
		t.Fatalf("galat dump harus diteruskan, got %v", err)
	}
	// Cadangan lama (di luar retensi) tetap ada karena tidak ada cadangan baru yang sukses.
	if got := namaDi(t, p.Dir); len(got) != 1 || !strings.HasPrefix(got[0], "pos-202611") {
		t.Errorf("isi direktori setelah gagal: %v", got)
	}
}

func TestSekaliMenolakBerkasKosong(t *testing.T) {
	p := pencadangUji(t, dumpSukses(""))
	if _, err := p.Sekali(context.Background()); err == nil || !strings.Contains(err.Error(), "kosong") {
		t.Fatalf("dump kosong harus ditolak, got %v", err)
	}
	if got := namaDi(t, p.Dir); len(got) != 0 {
		t.Errorf("berkas kosong tidak boleh tersisa: %v", got)
	}
}

func TestSekaliMenolakNamaBentrok(t *testing.T) {
	p := pencadangUji(t, dumpSukses("x"))
	if _, err := p.Sekali(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Sekali(context.Background()); err == nil {
		t.Fatal("cadangan dengan nama sama tidak boleh menimpa yang lama")
	}
}

func TestRetensi(t *testing.T) {
	p := pencadangUji(t, dumpSukses("x"))
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(p.Dir, 0o700))
	for _, n := range []string{
		"pos-20261201T030000Z.dump", // 19 hari: dihapus
		"pos-20261210T030000Z.dump", // 10 hari: dihapus
		"pos-20261215T030000Z.dump", // 5 hari: disimpan
		"catatan.txt",               // bukan cadangan: tak disentuh
		"pos-lama.dump",             // pola salah: tak disentuh
	} {
		must(os.WriteFile(filepath.Join(p.Dir, n), []byte("x"), 0o600))
	}
	// Sisa .tmp usang dihapus, yang baru (mungkin sedang berjalan) dibiarkan.
	usang := filepath.Join(p.Dir, "pos-20261101T030000Z.dump.tmp")
	baru := filepath.Join(p.Dir, "pos-20261220T020000Z.dump.tmp")
	must(os.WriteFile(usang, []byte("x"), 0o600))
	must(os.WriteFile(baru, []byte("x"), 0o600))
	must(os.Chtimes(usang, waktuUji.Add(-48*time.Hour), waktuUji.Add(-48*time.Hour)))
	must(os.Chtimes(baru, waktuUji.Add(-time.Minute), waktuUji.Add(-time.Minute)))

	if _, err := p.Sekali(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"catatan.txt", "pos-20261215T030000Z.dump", "pos-20261220T020000Z.dump.tmp", "pos-20261220T030000Z.dump", "pos-lama.dump"}
	if got := namaDi(t, p.Dir); !slices.Equal(got, want) {
		t.Errorf("isi direktori:\n got %v\nwant %v", got, want)
	}
}

func TestRetensiSelaluMenyimpanYangTerbaru(t *testing.T) {
	p := pencadangUji(t, dumpSukses("x"))
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"pos-20260101T030000Z.dump", "pos-20260102T030000Z.dump"} {
		if err := os.WriteFile(filepath.Join(p.Dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.bersihkan(waktuUji); err != nil {
		t.Fatal(err)
	}
	if got := namaDi(t, p.Dir); !slices.Equal(got, []string{"pos-20260102T030000Z.dump"}) {
		t.Errorf("cadangan terbaru harus selalu tersisa: %v", got)
	}
}

func TestJedaAwal(t *testing.T) {
	p := pencadangUji(t, dumpSukses("x"))
	if d := p.jedaAwal(); d != 0 {
		t.Errorf("tanpa cadangan harus langsung, got %v", d)
	}
	p.Sekarang = func() time.Time { return waktuUji.Add(-20 * time.Hour) }
	if _, err := p.Sekali(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.Sekarang = func() time.Time { return waktuUji }
	if d := p.jedaAwal(); d != 4*time.Hour {
		t.Errorf("sisa waktu salah: %v", d)
	}
	p.Sekarang = func() time.Time { return waktuUji.Add(10 * time.Hour) }
	if d := p.jedaAwal(); d != 0 {
		t.Errorf("cadangan sudah lewat interval harus langsung, got %v", d)
	}
}

func TestBerkalaMengulangDanPulihSetelahGagal(t *testing.T) {
	var mu sync.Mutex
	panggilan := 0
	selesai := make(chan struct{})
	ctx, batal := context.WithCancel(context.Background())
	defer batal()
	p := &Pencadang{
		Konfig: Konfig{Dir: filepath.Join(t.TempDir(), "c"), Interval: 20 * time.Millisecond, RetensiHari: 7, DatabaseURL: "x"},
		Dump: func(_ context.Context, _, berkas string) error {
			mu.Lock()
			defer mu.Unlock()
			panggilan++
			if panggilan == 1 {
				return errors.New("gagal sekali")
			}
			if panggilan == 3 {
				defer close(selesai)
			}
			return os.WriteFile(berkas, []byte("x"), 0o600)
		},
		// Nama berkas berbasis detik: majukan jam tiap panggilan agar tidak bentrok.
		Sekarang: func() func() time.Time {
			n := 0
			return func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				n++
				return waktuUji.Add(time.Duration(n) * time.Second)
			}
		}(),
		JedaUlang: 5 * time.Millisecond,
		Log:       func(string, ...any) {},
	}
	hasil := make(chan error, 1)
	go func() { hasil <- p.Berkala(ctx) }()
	select {
	case <-selesai:
	case <-time.After(5 * time.Second):
		t.Fatal("jadwal tidak berjalan berulang")
	}
	batal()
	if err := <-hasil; err != nil {
		t.Fatalf("pembatalan konteks bukan galat, got %v", err)
	}
}

func TestPgDumpMeneruskanKredensialLewatEnvironmentBukanArgumen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("memakai skrip sh")
	}
	dir := t.TempDir()
	skrip := filepath.Join(dir, "pg_dump_palsu")
	keluar := filepath.Join(dir, "keluar.txt")
	isi := "#!/bin/sh\n" +
		"for a in \"$@\"; do case \"$a\" in --file=*) f=\"${a#--file=}\";; esac; done\n" +
		"echo dump > \"$f\"\n" +
		"{ printf 'ARG:%s\\n' \"$@\"; env; } > '" + keluar + "'\n"
	if err := os.WriteFile(skrip, []byte(isi), 0o700); err != nil {
		t.Fatal(err)
	}
	// Rahasia aplikasi di environment proses tidak boleh sampai ke pg_dump; variabel PG* dan PATH ikut.
	t.Setenv("AUTH_SECRET", "rahasia-aplikasi-auth")
	t.Setenv("DATABASE_URL", "postgres://x:rahasia-db-url@h/d")
	t.Setenv("PGCONNECT_TIMEOUT", "7")

	p := &Pencadang{
		Konfig:   Konfig{Dir: filepath.Join(dir, "c"), Interval: time.Hour, RetensiHari: 7, DatabaseURL: "postgres://pengguna:rahasia%21@db.internal:5433/pos?sslmode=verify-full&sslrootcert=/etc/ca.pem"},
		Dump:     pgDump(skrip),
		Sekarang: func() time.Time { return waktuUji },
		Log:      func(string, ...any) {},
	}
	if _, err := p.Sekali(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(keluar)
	if err != nil {
		t.Fatal(err)
	}
	out := string(b)
	for _, want := range []string{"ARG:--format=custom", "ARG:--no-password", "PGHOST=db.internal", "PGPORT=5433", "PGUSER=pengguna",
		"PGPASSWORD=rahasia!", "PGDATABASE=pos", "PGSSLMODE=verify-full", "PGSSLROOTCERT=/etc/ca.pem", "PGCONNECT_TIMEOUT=7", "PATH="} {
		if !strings.Contains(out, want) {
			t.Errorf("keluaran pg_dump tidak memuat %q:\n%s", want, out)
		}
	}
	for _, dilarang := range []string{"AUTH_SECRET", "rahasia-aplikasi-auth", "rahasia-db-url", "DATABASE_URL="} {
		if strings.Contains(out, dilarang) {
			t.Errorf("environment pg_dump memuat %q:\n%s", dilarang, out)
		}
	}
	for _, baris := range strings.Split(out, "\n") {
		if strings.HasPrefix(baris, "ARG:") && (strings.Contains(baris, "rahasia") || strings.Contains(baris, "postgres://")) {
			t.Errorf("kredensial bocor di argumen: %s", baris)
		}
	}
}

func TestPgDumpGagalMenyertakanPesanTanpaKataSandi(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("memakai skrip sh")
	}
	skrip := filepath.Join(t.TempDir(), "pg_dump_gagal")
	if err := os.WriteFile(skrip, []byte("#!/bin/sh\necho 'FATAL: koneksi ditolak' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := pgDump(skrip)(context.Background(), "postgres://u:rahasia@db/pos", filepath.Join(t.TempDir(), "x"))
	if err == nil || !strings.Contains(err.Error(), "koneksi ditolak") || strings.Contains(err.Error(), "rahasia") {
		t.Fatalf("galat harus informatif tanpa kata sandi, got %v", err)
	}
}

func TestBaruGagalCepatBilaPgDumpTidakAda(t *testing.T) {
	_, err := Baru(Konfig{Dir: t.TempDir(), DatabaseURL: "postgres://u:p@db/pos", PgDump: filepath.Join(t.TempDir(), "tidak-ada")})
	if err == nil || !strings.Contains(err.Error(), "pg_dump") {
		t.Fatalf("got %v", err)
	}
}

func pgDumpPalsu(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("butuh sh")
	}
	return path // berkas yang ada dan bisa dieksekusi; tidak dijalankan oleh Baru
}

func TestBaruGagalCepatBilaDSNTidakBisaDiterjemahkan(t *testing.T) {
	for _, dsn := range []string{"", "bukan dsn", "postgres://u:rahasia@db:port/pos", "host=db password='belum ditutup"} {
		_, err := Baru(Konfig{Dir: t.TempDir(), DatabaseURL: dsn, PgDump: pgDumpPalsu(t)})
		if err == nil {
			t.Errorf("%q harus ditolak saat start", dsn)
		} else if strings.Contains(err.Error(), "rahasia") {
			t.Errorf("galat membocorkan DSN: %v", err)
		}
	}
}

func TestBaruMenerimaDSNDenganParameterKhususPgx(t *testing.T) {
	dsn := "postgres://u:rahasia@db:5432/pos?sslmode=require&pool_max_conns=10&default_query_exec_mode=simple_protocol&statement_cache_capacity=0&search_path=pos"
	if _, err := Baru(Konfig{Dir: t.TempDir(), DatabaseURL: dsn, PgDump: pgDumpPalsu(t)}); err != nil {
		t.Fatalf("DSN valid bagi aplikasi tidak boleh ditolak: %v", err)
	}
	env, diabaikan, err := envDariDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"default_query_exec_mode", "pool_max_conns", "search_path", "statement_cache_capacity"}; !slices.Equal(diabaikan, want) {
		t.Errorf("diabaikan = %v, want %v", diabaikan, want)
	}
	if !slices.Contains(env, "PGSSLMODE=require") || !slices.Contains(env, "PGPASSWORD=rahasia") {
		t.Errorf("parameter libpq harus tetap diteruskan: %v", env)
	}
}

func TestSekaliMembatalkanDumpSetelahBatasWaktu(t *testing.T) {
	p := pencadangUji(t, func(ctx context.Context, _, _ string) error {
		<-ctx.Done()
		return ctx.Err()
	})
	p.Batas = 20 * time.Millisecond
	_, err := p.Sekali(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("batas waktu harus membatalkan dump, got %v", err)
	}
	if got := namaDi(t, p.Dir); len(got) != 0 {
		t.Errorf("tidak boleh ada sisa berkas: %v", got)
	}
}

func TestEnvAnakHanyaMeneruskanVariabelMinimal(t *testing.T) {
	got := envAnak([]string{
		"PATH=/usr/bin", "HOME=/home/app", "LANG=C", "LC_ALL=C", "PGSSLMODE=require", "PGHOST=lama",
		"AUTH_SECRET=s", "DATABASE_URL=postgres://u:p@h/d", "ADDR=:8080", "BACKUP_DIR=/b",
	}, []string{"PGHOST=baru"})
	want := []string{"PATH=/usr/bin", "HOME=/home/app", "LANG=C", "LC_ALL=C", "PGSSLMODE=require", "PGHOST=lama", "PGHOST=baru"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v (PGHOST dari DSN harus terakhir agar menang)", got, want)
	}
}

func TestEnvDariDSN(t *testing.T) {
	ambil := func(dsn string) map[string]string {
		t.Helper()
		env, _, err := envDariDSN(dsn)
		if err != nil {
			t.Fatalf("%q: %v", dsn, err)
		}
		m := map[string]string{}
		for _, e := range env {
			k, v, _ := strings.Cut(e, "=")
			m[k] = v
		}
		return m
	}
	m := ambil("host=db port=5432 user=u password='sandi dengan spasi \\' dan \\\\' dbname=pos sslmode=require")
	if m["PGPASSWORD"] != `sandi dengan spasi ' dan \` || m["PGHOST"] != "db" || m["PGDATABASE"] != "pos" || m["PGSSLMODE"] != "require" {
		t.Errorf("key=value: %v", m)
	}
	m = ambil("postgresql://u@[::1]:5432/pos")
	if m["PGHOST"] != "::1" || m["PGUSER"] != "u" || m["PGDATABASE"] != "pos" || m["PGPASSWORD"] != "" {
		t.Errorf("url ipv6 tanpa sandi: %v", m)
	}

	for _, dsn := range []string{
		"postgres://u:rahasia@db:port/pos", // port tidak valid
		"host=db password='belum ditutup",
		"bukan dsn",
		"password=rahasia host=d\x00b",
	} {
		_, _, err := envDariDSN(dsn)
		if err == nil {
			t.Errorf("%q harus ditolak", dsn)
		} else if strings.Contains(err.Error(), "rahasia") {
			t.Errorf("galat membocorkan DSN: %v", err)
		}
	}
}
