package migrasi

import (
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Test ini memeriksa struktur berkas SQL tanpa database: tabel, kolom, FK, dan urutan drop.

type tabel struct {
	nama    string
	urutan  int
	kolom   map[string]bool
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
	reCreateTable = regexp.MustCompile(`(?is)^\s*CREATE TABLE (\w+)\s*\((.*)\)\s*$`)
	reCreateIndex = regexp.MustCompile(`(?is)^\s*CREATE (?:UNIQUE )?INDEX \w+ ON (\w+)\s*\(([^)]*(?:\([^)]*\))?[^)]*)\)`)
	reReferences  = regexp.MustCompile(`(?i)REFERENCES (\w+)\s*\(([^)]*)\)`)
	reForeignKey  = regexp.MustCompile(`(?i)^FOREIGN KEY\s*\(([^)]*)\)`)
	reUniqueTbl   = regexp.MustCompile(`(?i)^UNIQUE\s*\(([^)]*)\)`)
	rePKTbl       = regexp.MustCompile(`(?i)^PRIMARY KEY\s*\(([^)]*)\)`)
	reDropTable   = regexp.MustCompile(`(?i)^\s*DROP TABLE IF EXISTS (\w+)\s*$`)
)

func bacaSQL(t *testing.T, nama string) []string {
	t.Helper()
	b, err := FS.ReadFile(nama)
	if err != nil {
		t.Fatalf("baca %s: %v", nama, err)
	}
	var sb strings.Builder
	for _, l := range strings.Split(string(b), "\n") {
		if i := strings.Index(l, "--"); i >= 0 {
			l = l[:i]
		}
		sb.WriteString(l + "\n")
	}
	var out []string
	for _, s := range strings.Split(sb.String(), ";") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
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
	for _, stmt := range bacaSQL(t, "0001_skema_multi_cabang.up.sql") {
		m := reCreateTable.FindStringSubmatch(stmt)
		if m == nil {
			continue
		}
		tb := &tabel{nama: m[1], urutan: len(urut), kolom: map[string]bool{}}
		for _, l := range strings.Split(m[2], "\n") {
			l = strings.TrimSuffix(strings.TrimSpace(l), ",")
			if l == "" {
				continue
			}
			awal := strings.ToUpper(strings.Fields(l)[0])
			switch awal {
			case "CONSTRAINT", "CHECK":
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
				nk := strings.Fields(l)[0]
				tb.kolom[nk] = true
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
	for _, n := range []string{"terminal_kasir", "shift", "produk_cabang", "purchase_order", "penerimaan_barang", "stok_opname", "transaksi", "mutasi_stok", "urutan_dokumen"} {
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
			ada := false
			for _, u := range tujuan.unik {
				if samaSet(u, r.kolom) {
					ada = true
				}
			}
			if !ada {
				t.Errorf("%s: %s(%s) bukan PRIMARY KEY/UNIQUE", tb.nama, r.tabel, strings.Join(r.kolom, ","))
			}
		}
	}
	if jumlah == 0 {
		t.Fatal("tidak ada FK terbaca; parser rusak")
	}
}

func TestIndeksMerujukKolomAda(t *testing.T) {
	tabels, _ := parseTabel(t)
	reIdent := regexp.MustCompile(`^\w+$`)
	n := 0
	for _, stmt := range bacaSQL(t, "0001_skema_multi_cabang.up.sql") {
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
	for i, stmt := range bacaSQL(t, "0001_skema_multi_cabang.down.sql") {
		m := reDropTable.FindStringSubmatch(stmt)
		if m == nil {
			t.Fatalf("pernyataan down tidak dikenal: %s", stmt)
		}
		posisi[m[1]] = i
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
