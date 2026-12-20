package migrasi

import (
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Sebagian besar test memeriksa struktur berkas SQL tanpa database: tabel, kolom, FK, dan urutan drop.
// TestMigrasiDiPostgres menjalankan SQL sungguhan lewat psql bila TEST_DATABASE_URL diisi.

type tabel struct {
	nama    string
	urutan  int
	kolom   map[string]bool
	tipe    map[string]string
	cek     []string
	unik    [][]string
	rujukan []rujukan
}

type rujukan struct {
	lokal  []string
	tabel  string
	kolom  []string
	barisT string
}

var (
	reCreateTable  = regexp.MustCompile(`(?is)^\s*CREATE TABLE (\w+)\s*\((.*)\)\s*$`)
	reCreateIndex  = regexp.MustCompile(`(?is)^\s*CREATE (?:UNIQUE )?INDEX \w+ ON (\w+)\s*\(([^)]*(?:\([^)]*\))?[^)]*)\)`)
	reReferences   = regexp.MustCompile(`(?i)REFERENCES (\w+)\s*\(([^)]*)\)`)
	reForeignKey   = regexp.MustCompile(`(?i)^FOREIGN KEY\s*\(([^)]*)\)`)
	reUniqueTbl    = regexp.MustCompile(`(?i)^UNIQUE\s*\(([^)]*)\)`)
	rePKTbl        = regexp.MustCompile(`(?i)^PRIMARY KEY\s*\(([^)]*)\)`)
	reDropTable    = regexp.MustCompile(`(?i)^\s*DROP TABLE IF EXISTS (\w+)\s*$`)
	reDropFunction = regexp.MustCompile(`(?i)^\s*DROP FUNCTION IF EXISTS \w+\(\)\s*$`)
)

const (
	berkasUp   = "0001_skema_multi_cabang.up.sql"
	berkasDown = "0001_skema_multi_cabang.down.sql"
)

// pecahPernyataan memisah SQL pada ';' di luar blok $$ ... $$ dan membuang komentar '--'.
func pecahPernyataan(src string) []string {
	var bersih strings.Builder
	for _, l := range strings.Split(src, "\n") {
		if i := strings.Index(l, "--"); i >= 0 {
			l = l[:i]
		}
		bersih.WriteString(l + "\n")
	}
	s := bersih.String()
	var out []string
	var cur strings.Builder
	dalamDolar := false
	for i := 0; i < len(s); i++ {
		if strings.HasPrefix(s[i:], "$$") {
			dalamDolar = !dalamDolar
			cur.WriteString("$$")
			i++
			continue
		}
		if s[i] == ';' && !dalamDolar {
			if p := strings.TrimSpace(cur.String()); p != "" {
				out = append(out, p)
			}
			cur.Reset()
			continue
		}
		cur.WriteByte(s[i])
	}
	if p := strings.TrimSpace(cur.String()); p != "" {
		out = append(out, p)
	}
	return out
}

func bacaSQL(t *testing.T, nama string) []string {
	t.Helper()
	b, err := FS.ReadFile(nama)
	if err != nil {
		t.Fatalf("baca %s: %v", nama, err)
	}
	return pecahPernyataan(string(b))
}

func daftar(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		out = append(out, strings.TrimSpace(p))
	}
	return out
}

func parseTabel(t *testing.T) (map[string]*tabel, []string) {
	t.Helper()
	tabels := map[string]*tabel{}
	var urut []string
	for _, stmt := range bacaSQL(t, berkasUp) {
		m := reCreateTable.FindStringSubmatch(stmt)
		if m == nil {
			continue
		}
		tb := &tabel{nama: m[1], urutan: len(urut), kolom: map[string]bool{}, tipe: map[string]string{}}
		for _, l := range strings.Split(m[2], "\n") {
			l = strings.TrimSuffix(strings.TrimSpace(l), ",")
			if l == "" {
				continue
			}
			awal := strings.ToUpper(strings.Fields(l)[0])
			switch awal {
			case "CONSTRAINT", "CHECK":
				tb.cek = append(tb.cek, l)
			case "FOREIGN":
				fk := reForeignKey.FindStringSubmatch(l)
				ref := reReferences.FindStringSubmatch(l)
				if fk == nil || ref == nil {
					t.Fatalf("%s: FOREIGN KEY tidak terbaca: %s", tb.nama, l)
				}
				tb.rujukan = append(tb.rujukan, rujukan{daftar(fk[1]), ref[1], daftar(ref[2]), l})
			case "UNIQUE":
				if u := reUniqueTbl.FindStringSubmatch(l); u != nil {
					tb.unik = append(tb.unik, daftar(u[1]))
				}
			case "PRIMARY":
				if u := rePKTbl.FindStringSubmatch(l); u != nil {
					tb.unik = append(tb.unik, daftar(u[1]))
				}
			default:
				f := strings.Fields(l)
				nk := f[0]
				tb.kolom[nk] = true
				if len(f) > 1 {
					tb.tipe[nk] = strings.ToUpper(f[1])
				}
				up := strings.ToUpper(l)
				if strings.Contains(up, "PRIMARY KEY") || strings.HasSuffix(up, " UNIQUE") || strings.Contains(up, " UNIQUE ") {
					tb.unik = append(tb.unik, []string{nk})
				}
				if ref := reReferences.FindStringSubmatch(l); ref != nil {
					tb.rujukan = append(tb.rujukan, rujukan{[]string{nk}, ref[1], daftar(ref[2]), l})
				}
			}
		}
		tabels[tb.nama] = tb
		urut = append(urut, tb.nama)
	}
	return tabels, urut
}

func samaSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x, y := append([]string(nil), a...), append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

func samaUrutan(a, b []string) bool {
	return strings.Join(a, ",") == strings.Join(b, ",")
}

func punyaFK(tb *tabel, lokal []string, tujuan string, kolom []string) bool {
	for _, r := range tb.rujukan {
		if r.tabel == tujuan && samaUrutan(r.lokal, lokal) && samaUrutan(r.kolom, kolom) {
			return true
		}
	}
	return false
}

func punyaUnik(tb *tabel, kolom ...string) bool {
	for _, u := range tb.unik {
		if samaSet(u, kolom) {
			return true
		}
	}
	return false
}

func TestEntitasUtamaAda(t *testing.T) {
	tabels, _ := parseTabel(t)
	wajib := []string{
		"cabang", "pengguna", "terminal_kasir", "shift", "produk", "produk_cabang", "promo",
		"supplier", "purchase_order", "po_item", "penerimaan_barang", "penerimaan_item",
		"transfer_stok", "transfer_stok_item", "stok_opname", "stok_opname_item",
		"transaksi", "transaksi_item", "pembayaran", "permintaan_pembatalan", "mutasi_stok",
	}
	for _, n := range wajib {
		if tabels[n] == nil {
			t.Errorf("tabel %s tidak ada", n)
		}
	}
}

func TestTabelOperasionalTerikatCabang(t *testing.T) {
	tabels, _ := parseTabel(t)
	for _, n := range []string{"terminal_kasir", "shift", "produk_cabang", "purchase_order", "penerimaan_barang", "stok_opname", "transaksi", "transaksi_item", "mutasi_stok", "urutan_dokumen"} {
		if tabels[n] == nil || !tabels[n].kolom["cabang_id"] {
			t.Errorf("%s harus punya kolom cabang_id", n)
		}
	}
	for _, k := range []string{"dari_cabang_id", "ke_cabang_id"} {
		if !tabels["transfer_stok"].kolom[k] {
			t.Errorf("transfer_stok harus punya kolom %s", k)
		}
	}
}

func TestForeignKeyValid(t *testing.T) {
	tabels, _ := parseTabel(t)
	jumlah := 0
	for _, tb := range tabels {
		for _, r := range tb.rujukan {
			jumlah++
			tujuan := tabels[r.tabel]
			if tujuan == nil {
				t.Errorf("%s: merujuk tabel %s yang tidak ada (%s)", tb.nama, r.tabel, r.barisT)
				continue
			}
			if tujuan.urutan >= tb.urutan {
				t.Errorf("%s: merujuk %s yang dibuat belakangan", tb.nama, r.tabel)
			}
			if len(r.lokal) != len(r.kolom) {
				t.Errorf("%s: jumlah kolom FK tidak sama: %s", tb.nama, r.barisT)
			}
			for _, k := range r.lokal {
				if !tb.kolom[k] {
					t.Errorf("%s: kolom lokal %s tidak ada", tb.nama, k)
				}
			}
			for _, k := range r.kolom {
				if !tujuan.kolom[k] {
					t.Errorf("%s: kolom %s.%s tidak ada", tb.nama, r.tabel, k)
				}
			}
			if !punyaUnik(tujuan, r.kolom...) {
				t.Errorf("%s: %s(%s) bukan PRIMARY KEY/UNIQUE", tb.nama, r.tabel, strings.Join(r.kolom, ","))
			}
		}
	}
	if jumlah == 0 {
		t.Fatal("tidak ada FK terbaca; parser rusak")
	}
}

// Nomor dokumen harus unik per cabang, bukan global, karena urutan_dokumen dihitung per cabang.
func TestNomorDokumenUnikPerCabang(t *testing.T) {
	tabels, _ := parseTabel(t)
	kasus := []struct{ tabel, cabang string }{
		{"purchase_order", "cabang_id"},
		{"transfer_stok", "dari_cabang_id"},
		{"stok_opname", "cabang_id"},
		{"transaksi", "cabang_id"},
	}
	for _, k := range kasus {
		tb := tabels[k.tabel]
		if !punyaUnik(tb, k.cabang, "nomor") {
			t.Errorf("%s: harus UNIQUE (%s, nomor)", k.tabel, k.cabang)
		}
		if punyaUnik(tb, "nomor") {
			t.Errorf("%s: nomor tidak boleh UNIQUE global", k.tabel)
		}
	}
	u := tabels["urutan_dokumen"]
	if !u.kolom["periode"] || u.kolom["tanggal"] || !punyaUnik(u, "cabang_id", "jenis", "periode") {
		t.Error("urutan_dokumen harus berkunci (cabang_id, jenis, periode)")
	}
}

// Kepemilikan lintas cabang harus dijaga FK komposit.
func TestKepemilikanLintasCabangDijagaFK(t *testing.T) {
	tabels, _ := parseTabel(t)
	kasus := []struct {
		tabel  string
		lokal  []string
		tujuan string
		kolom  []string
	}{
		{"shift", []string{"cabang_id", "kasir_id"}, "pengguna", []string{"cabang_id", "id"}},
		{"shift", []string{"cabang_id", "terminal_id"}, "terminal_kasir", []string{"cabang_id", "id"}},
		{"transaksi", []string{"cabang_id", "shift_id", "kasir_id"}, "shift", []string{"cabang_id", "id", "kasir_id"}},
		{"transaksi_item", []string{"cabang_id", "transaksi_id"}, "transaksi", []string{"cabang_id", "id"}},
		{"transaksi_item", []string{"cabang_id", "produk_id"}, "produk_cabang", []string{"cabang_id", "produk_id"}},
		{"transaksi_item", []string{"promo_id", "produk_id"}, "promo", []string{"id", "produk_id"}},
		{"penerimaan_barang", []string{"cabang_id", "po_id"}, "purchase_order", []string{"cabang_id", "id"}},
		{"penerimaan_item", []string{"penerimaan_id", "po_id"}, "penerimaan_barang", []string{"id", "po_id"}},
		{"penerimaan_item", []string{"po_item_id", "po_id", "produk_id"}, "po_item", []string{"id", "po_id", "produk_id"}},
		{"mutasi_stok", []string{"cabang_id", "produk_id"}, "produk_cabang", []string{"cabang_id", "produk_id"}},
		{"mutasi_stok", []string{"cabang_id", "transaksi_id"}, "transaksi", []string{"cabang_id", "id"}},
		{"mutasi_stok", []string{"cabang_id", "penerimaan_id"}, "penerimaan_barang", []string{"cabang_id", "id"}},
		{"mutasi_stok", []string{"cabang_id", "opname_id"}, "stok_opname", []string{"cabang_id", "id"}},
		{"mutasi_stok", []string{"transfer_keluar_id", "cabang_id"}, "transfer_stok", []string{"id", "dari_cabang_id"}},
		{"mutasi_stok", []string{"transfer_masuk_id", "cabang_id"}, "transfer_stok", []string{"id", "ke_cabang_id"}},
	}
	for _, k := range kasus {
		if !punyaFK(tabels[k.tabel], k.lokal, k.tujuan, k.kolom) {
			t.Errorf("%s: FK (%s) -> %s(%s) tidak ada", k.tabel, strings.Join(k.lokal, ","), k.tujuan, strings.Join(k.kolom, ","))
		}
	}
	// Kasir tidak boleh hanya dirujuk ke pengguna(id) tanpa cabang.
	for _, n := range []string{"shift", "transaksi"} {
		if punyaFK(tabels[n], []string{"kasir_id"}, "pengguna", []string{"id"}) {
			t.Errorf("%s.kasir_id tidak boleh merujuk pengguna(id) tanpa cabang", n)
		}
	}
	// mutasi_stok tidak lagi memakai referensi polimorfik tanpa FK.
	for _, k := range []string{"referensi_tipe", "referensi_id"} {
		if tabels["mutasi_stok"].kolom[k] {
			t.Errorf("mutasi_stok tidak boleh punya kolom polimorfik %s", k)
		}
	}
}

// Setiap kolom TEXT harus dibatasi: panjang (char_length), daftar nilai (IN), atau pola (~).
func TestKolomTextDibatasi(t *testing.T) {
	tabels, _ := parseTabel(t)
	n := 0
	for _, tb := range tabels {
		for kol, tp := range tb.tipe {
			if tp != "TEXT" {
				continue
			}
			n++
			reBatas := regexp.MustCompile(`char_length\(` + kol + `\)|\b` + kol + ` IN \(|\b` + kol + ` ~ `)
			ada := false
			for _, c := range tb.cek {
				if reBatas.MatchString(c) {
					ada = true
				}
			}
			if !ada {
				t.Errorf("%s.%s: kolom TEXT tanpa batas panjang/nilai", tb.nama, kol)
			}
		}
	}
	if n == 0 {
		t.Fatal("tidak ada kolom TEXT terbaca; parser rusak")
	}
}

func TestMutasiStokAppendOnly(t *testing.T) {
	var up []string
	for _, s := range bacaSQL(t, berkasUp) {
		up = append(up, strings.Join(strings.Fields(s), " "))
	}
	semua := strings.Join(up, "\n")
	for _, w := range []string{
		"BEFORE UPDATE OR DELETE ON mutasi_stok FOR EACH ROW",
		"BEFORE TRUNCATE ON mutasi_stok FOR EACH STATEMENT",
		"CREATE FUNCTION mutasi_stok_tolak_ubah()",
	} {
		if !strings.Contains(semua, w) {
			t.Errorf("up.sql tidak memuat %q", w)
		}
	}
}

func TestPembatalanSatuDisetujuiPerTransaksi(t *testing.T) {
	var ada bool
	for _, s := range bacaSQL(t, berkasUp) {
		f := strings.Join(strings.Fields(s), " ")
		if strings.Contains(f, "CREATE UNIQUE INDEX pembatalan_satu_disetujui ON permintaan_pembatalan (transaksi_id) WHERE status = 'disetujui'") {
			ada = true
		}
	}
	if !ada {
		t.Error("harus ada unique index satu pembatalan disetujui per transaksi")
	}
}

func TestIndeksMerujukKolomAda(t *testing.T) {
	tabels, _ := parseTabel(t)
	reIdent := regexp.MustCompile(`^\w+$`)
	n := 0
	for _, stmt := range bacaSQL(t, berkasUp) {
		m := reCreateIndex.FindStringSubmatch(stmt)
		if m == nil {
			continue
		}
		n++
		tb := tabels[m[1]]
		if tb == nil {
			t.Errorf("indeks pada tabel %s yang tidak ada", m[1])
			continue
		}
		for _, k := range daftar(m[2]) {
			if reIdent.MatchString(k) && !tb.kolom[k] {
				t.Errorf("indeks pada %s: kolom %s tidak ada", m[1], k)
			}
		}
	}
	if n == 0 {
		t.Fatal("tidak ada indeks terbaca; parser rusak")
	}
}

func TestDownMenghapusSemuaTabelDenganUrutanBenar(t *testing.T) {
	tabels, _ := parseTabel(t)
	posisi := map[string]int{}
	fungsi := 0
	for i, stmt := range bacaSQL(t, berkasDown) {
		if reDropFunction.MatchString(stmt) {
			fungsi++
			continue
		}
		m := reDropTable.FindStringSubmatch(stmt)
		if m == nil {
			t.Fatalf("pernyataan down tidak dikenal: %s", stmt)
		}
		posisi[m[1]] = i
	}
	if fungsi != 1 {
		t.Errorf("down harus menghapus 1 fungsi, dapat %d", fungsi)
	}
	for n := range tabels {
		if _, ok := posisi[n]; !ok {
			t.Errorf("down tidak menghapus tabel %s", n)
		}
	}
	for n := range posisi {
		if tabels[n] == nil {
			t.Errorf("down menghapus tabel %s yang tidak dibuat up", n)
		}
	}
	// Tabel yang merujuk harus dihapus lebih dulu daripada tabel yang dirujuk.
	for _, tb := range tabels {
		for _, r := range tb.rujukan {
			if posisi[tb.nama] > posisi[r.tabel] {
				t.Errorf("down: %s harus dihapus sebelum %s", tb.nama, r.tabel)
			}
		}
	}
}

// --- Integrasi PostgreSQL (opsional) -------------------------------------------------------

func psql(t *testing.T, bin, url string, arg ...string) (string, error) {
	t.Helper()
	args := append([]string{url, "-X", "-q", "-v", "ON_ERROR_STOP=1"}, arg...)
	out, err := exec.Command(bin, args...).CombinedOutput()
	return string(out), err
}

func wajibBerhasil(t *testing.T, bin, url string, arg ...string) {
	t.Helper()
	if out, err := psql(t, bin, url, arg...); err != nil {
		t.Fatalf("psql %v gagal: %v\n%s", arg, err, out)
	}
}

func wajibGagal(t *testing.T, bin, url, sql, alasan string) {
	t.Helper()
	if out, err := psql(t, bin, url, "-c", sql); err == nil {
		t.Errorf("seharusnya ditolak (%s): %s\n%s", alasan, sql, out)
	}
}

const fixtureSQL = `
INSERT INTO cabang(kode, nama) VALUES ('SDA', 'Sidoarjo'), ('SBY', 'Surabaya');
INSERT INTO pengguna(nama_pengguna, nama_lengkap, kata_sandi_hash, peran, cabang_id)
    SELECT 'kasir_' || kode, 'Kasir ' || kode, 'x', 'kasir', id FROM cabang;
INSERT INTO terminal_kasir(cabang_id, nama) SELECT id, 'Kasir 1' FROM cabang;
INSERT INTO supplier(nama) VALUES ('CV Sumber Rejeki');
INSERT INTO purchase_order(cabang_id, nomor, supplier_id, tanggal, dibuat_oleh)
    SELECT c.id, 'PO-2505-001', (SELECT min(id) FROM supplier), DATE '2025-05-12', p.id
    FROM cabang c JOIN pengguna p ON p.cabang_id = c.id;
INSERT INTO produk(barcode, nama, harga_jual) VALUES ('8991002101234', 'Indomie Goreng 85g', 3500);
INSERT INTO produk_cabang(cabang_id, produk_id, stok) SELECT id, (SELECT min(id) FROM produk), 5 FROM cabang;
INSERT INTO mutasi_stok(cabang_id, produk_id, jenis, qty, stok_setelah, dibuat_oleh)
    SELECT pc.cabang_id, pc.produk_id, 'stok_masuk', 5, 5, (SELECT min(id) FROM pengguna) FROM produk_cabang pc;
`

// Butuh database KOSONG yang boleh dihapus isinya: up -> down -> up -> pemeriksaan -> down.
func TestMigrasiDiPostgres(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL tidak diisi")
	}
	bin, err := exec.LookPath("psql")
	if err != nil {
		t.Skip("psql tidak ditemukan di PATH")
	}
	wajibBerhasil(t, bin, url, "-f", berkasUp)
	wajibBerhasil(t, bin, url, "-f", berkasDown)
	wajibBerhasil(t, bin, url, "-f", berkasUp)
	defer func() { wajibBerhasil(t, bin, url, "-f", berkasDown) }()

	// Nomor PO yang sama di dua cabang berbeda harus diterima.
	wajibBerhasil(t, bin, url, "-c", fixtureSQL)

	wajibGagal(t, bin, url, `INSERT INTO purchase_order(cabang_id, nomor, supplier_id, tanggal, dibuat_oleh)
		SELECT cabang_id, nomor, supplier_id, tanggal, dibuat_oleh FROM purchase_order LIMIT 1`, "nomor PO ganda dalam satu cabang")
	wajibGagal(t, bin, url, `INSERT INTO shift(cabang_id, terminal_id, kasir_id)
		SELECT t.cabang_id, t.id, p.id FROM terminal_kasir t JOIN pengguna p ON p.cabang_id <> t.cabang_id LIMIT 1`, "kasir cabang lain membuka shift")
	wajibGagal(t, bin, url, `UPDATE mutasi_stok SET catatan = 'ubah'`, "mutasi_stok append-only (UPDATE)")
	wajibGagal(t, bin, url, `DELETE FROM mutasi_stok`, "mutasi_stok append-only (DELETE)")
	wajibGagal(t, bin, url, `TRUNCATE mutasi_stok`, "mutasi_stok append-only (TRUNCATE)")
	wajibGagal(t, bin, url, `INSERT INTO produk(barcode, nama, harga_jual) VALUES (repeat('9', 51), 'X', 1)`, "barcode kepanjangan")
	wajibGagal(t, bin, url, `INSERT INTO mutasi_stok(cabang_id, produk_id, jenis, qty, stok_setelah, dibuat_oleh)
		SELECT cabang_id, produk_id, 'penjualan', -1, 4, (SELECT min(id) FROM pengguna) FROM produk_cabang LIMIT 1`, "penjualan tanpa transaksi sumber")
}
