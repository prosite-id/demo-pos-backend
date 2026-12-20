package produk

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// ---------------------------------------------------------------- pembuat .xlsx

// sel: string → teks (shared string), int/float64 → angka, nil → kosong.
type sel = any

func kolomHuruf(i int) string { return string(rune('A' + i)) }

// buatXLSX membuat berkas .xlsx minimal; baris pertama adalah header. Teks memakai sharedStrings.
func buatXLSX(t *testing.T, baris [][]sel) []byte {
	t.Helper()
	var bersama []string
	var sheet strings.Builder
	sheet.WriteString(`<?xml version="1.0"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
	for r, br := range baris {
		fmt.Fprintf(&sheet, `<row r="%d">`, r+1)
		for c, v := range br {
			ref := fmt.Sprintf("%s%d", kolomHuruf(c), r+1)
			switch x := v.(type) {
			case nil:
			case string:
				bersama = append(bersama, x)
				fmt.Fprintf(&sheet, `<c r="%s" t="s"><v>%d</v></c>`, ref, len(bersama)-1)
			default:
				fmt.Fprintf(&sheet, `<c r="%s"><v>%v</v></c>`, ref, x)
			}
		}
		sheet.WriteString(`</row>`)
	}
	sheet.WriteString(`</sheetData></worksheet>`)
	var ss strings.Builder
	ss.WriteString(`<?xml version="1.0"?><sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	for _, s := range bersama {
		var esc bytes.Buffer
		_ = xml.EscapeText(&esc, []byte(s))
		fmt.Fprintf(&ss, `<si><t>%s</t></si>`, esc.String())
	}
	ss.WriteString(`</sst>`)
	return zipkan(t, map[string]string{
		"xl/workbook.xml":            `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Produk" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="worksheet" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml":   sheet.String(),
		"xl/sharedStrings.xml":       ss.String(),
	})
}

func zipkan(t *testing.T, isi map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for nama, teks := range isi {
		w, err := zw.Create(nama)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(teks)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

var headerLengkap = []sel{"barcode", "nama", "satuan", "harga_beli", "harga_jual", "stok_minimum"}

// kirimImpor mengirim multipart dengan field "berkas".
func (e *env) kirimImpor(t *testing.T, id int64, berkas []byte) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("berkas", "produk.xlsx")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(berkas)
	_ = mw.Close()
	req := httptest.NewRequest("POST", "/api/produk/impor", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if id != 0 {
		req.Header.Set("Authorization", "Bearer "+e.token[id])
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	var m map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	return rec, m
}

func (e *env) impor(t *testing.T, id int64, baris [][]sel, want int) map[string]any {
	t.Helper()
	rec, m := e.kirimImpor(t, id, buatXLSX(t, baris))
	if rec.Code != want {
		t.Fatalf("impor: got %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
	return m
}

// ---------------------------------------------------------------- test

func TestImporBerhasil(t *testing.T) {
	e := siapkan(t)
	m := e.impor(t, idOwner, [][]sel{
		headerLengkap,
		{"8991002101234", "Indomie Goreng", "pcs", 2800, 3500, 100},
		{"8998866200301", "Teh Botol <Sosro> & Co", nil, 3900.0, 5000, nil}, // satuan/stok kosong → bawaan
		nil, // baris kosong dilewati
		{"0001234", "Beras 5kg", "karung", nil, 65000, 10},
	}, 201)
	if m["diimpor"] != float64(3) {
		t.Fatalf("diimpor = %v", m["diimpor"])
	}
	if len(e.store.produk) != 3 {
		t.Fatalf("produk tersimpan = %d", len(e.store.produk))
	}
	ctx := context.Background()
	p, _ := e.store.AmbilBarcode(ctx, "8998866200301")
	if p.Nama != "Teh Botol <Sosro> & Co" || p.Satuan != "pcs" || *p.HargaBeli != 3900 || p.HargaJual != 5000 {
		t.Errorf("produk = %+v", p)
	}
	if b, _ := e.store.AmbilBarcode(ctx, "0001234"); b == nil || *b.HargaBeli != 0 {
		t.Errorf("barcode berawalan nol / harga_beli kosong: %+v", b)
	}
	if s := e.store.cabang[[2]int64{1, 1}]; s == nil || s.StokMinimum != 100 {
		t.Errorf("stok minimum = %+v", s)
	}
}

func TestImporHeaderFleksibel(t *testing.T) {
	e := siapkan(t)
	e.impor(t, idOwner, [][]sel{
		{"Barcode", " Nama ", "Harga Jual"},
		{"111", "Gula", 14000},
	}, 201)
}

func TestImporAksesPerPeran(t *testing.T) {
	e := siapkan(t)
	berkas := buatXLSX(t, [][]sel{{"barcode", "nama", "harga_jual"}, {"1", "x", 1}})
	for id, want := range map[int64]int{0: 401, idKasir: 403, idKepalaToko: 403, idOwner: 201} {
		if rec, _ := e.kirimImpor(t, id, berkas); rec.Code != want {
			t.Errorf("pengguna %d: got %d, want %d", id, rec.Code, want)
		}
	}
}

func TestImporSemuaAtauTidakSamaSekali(t *testing.T) {
	e := siapkan(t)
	m := e.impor(t, idOwner, [][]sel{
		headerLengkap,
		{"111", "Valid", "pcs", 1000, 2000, 5},
		{"222", "", "pcs", 1000, 2000, 5},           // nama kosong
		{"333", "Harga salah", "pcs", "abc", -5, 5}, // harga_beli bukan angka, harga_jual negatif
		{"111", "Kembar", "pcs", 1, 2, 3},           // barcode kembar dalam berkas
		{"444", "Pecahan", "pcs", 1, 2.5, 3},        // bukan bilangan bulat
		{"5.5E+12", "Ilmiah", "pcs", 1, 2, 3},
		{"666", "Tanpa harga jual", "pcs", 1, nil, 3},
	}, 422)
	if len(e.store.produk) != 0 {
		t.Fatalf("tidak boleh ada produk tersimpan, ada %d", len(e.store.produk))
	}
	ks := m["kesalahan"].([]any)
	if m["jumlah_kesalahan"] != float64(len(ks)) || len(ks) != 7 {
		t.Fatalf("kesalahan = %v", ks)
	}
	adaKesalahan := func(baris float64, kolom string) bool {
		for _, k := range ks {
			k := k.(map[string]any)
			if k["baris"] == baris && k["kolom"] == kolom {
				return true
			}
		}
		return false
	}
	for _, c := range []struct {
		baris float64
		kolom string
	}{{3, "nama"}, {4, "harga_beli"}, {4, "harga_jual"}, {5, "barcode"}, {6, "harga_jual"}, {7, "barcode"}, {8, "harga_jual"}} {
		if !adaKesalahan(c.baris, c.kolom) {
			t.Errorf("tidak ada kesalahan baris %v kolom %s: %v", c.baris, c.kolom, ks)
		}
	}
}

func TestImporBarcodeSudahAda(t *testing.T) {
	e := siapkan(t)
	e.wajib(t, idOwner, "POST", "/api/produk", indomie, 201)
	m := e.impor(t, idOwner, [][]sel{
		headerLengkap,
		{"111", "Baru", "pcs", 1, 2, 3},
		{"8991002101234", "Bentrok", "pcs", 1, 2, 3},
	}, 409)
	ks := m["kesalahan"].([]any)
	if len(ks) != 1 || ks[0].(map[string]any)["baris"] != float64(3) {
		t.Fatalf("kesalahan = %v", ks)
	}
	if len(e.store.produk) != 1 {
		t.Fatalf("impor harus dibatalkan seluruhnya, produk = %d", len(e.store.produk))
	}
}

func TestImporHeaderSalah(t *testing.T) {
	e := siapkan(t)
	for nama, baris := range map[string][][]sel{
		"kolom wajib hilang": {{"barcode", "nama"}, {"1", "x"}},
		"kolom tak dikenal":  {{"barcode", "nama", "harga_jual", "hrg_beli"}, {"1", "x", 1, 1}},
		"header ganda":       {{"barcode", "nama", "harga_jual", "Harga Jual"}, {"1", "x", 1, 1}},
		"tanpa baris data":   {{"barcode", "nama", "harga_jual"}},
		"berkas kosong":      {},
	} {
		if rec, _ := e.kirimImpor(t, idOwner, buatXLSX(t, baris)); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400; body=%s", nama, rec.Code, rec.Body.String())
		}
	}
	if len(e.store.produk) != 0 {
		t.Errorf("produk tersimpan = %d", len(e.store.produk))
	}
}

func TestImporBerkasTidakValid(t *testing.T) {
	e := siapkan(t)
	for nama, data := range map[string][]byte{
		"bukan zip":  []byte("a,b,c\n1,2,3\n"),
		"zip kosong": zipkan(t, map[string]string{"x.txt": "hai"}),
		"xml rusak": zipkan(t, map[string]string{
			"xl/workbook.xml": "<workbook", "xl/_rels/workbook.xml.rels": "<x/>",
		}),
	} {
		if rec, _ := e.kirimImpor(t, idOwner, data); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400; body=%s", nama, rec.Code, rec.Body.String())
		}
	}
	// field berkas hilang / bukan multipart
	req := httptest.NewRequest("POST", "/api/produk/impor", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+e.token[idOwner])
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("bukan multipart: got %d", rec.Code)
	}
}

func TestImporTerlaluBesar(t *testing.T) {
	e := siapkan(t)
	if rec, _ := e.kirimImpor(t, idOwner, bytes.Repeat([]byte("x"), maksBerkasImpor+(512<<10))); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("berkas besar: got %d, want 413", rec.Code)
	}
	baris := [][]sel{{"barcode", "nama", "harga_jual"}}
	for i := 0; i <= maksBarisImpor; i++ { // maksBarisImpor+1 baris data
		baris = append(baris, []sel{fmt.Sprintf("B%d", i), "x", 1})
	}
	if rec, _ := e.kirimImpor(t, idOwner, buatXLSX(t, baris)); rec.Code != http.StatusBadRequest {
		t.Errorf("terlalu banyak baris: got %d, want 400", rec.Code)
	}
	if len(e.store.produk) != 0 {
		t.Errorf("produk tersimpan = %d", len(e.store.produk))
	}
}

func TestImporZipBomb(t *testing.T) {
	e := siapkan(t)
	isi := map[string]string{
		"xl/workbook.xml":            `<workbook xmlns="x" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="a" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml":   "<worksheet><sheetData>" + strings.Repeat(" ", maksUkuranXML+1) + "</sheetData></worksheet>",
	}
	if rec, _ := e.kirimImpor(t, idOwner, zipkan(t, isi)); rec.Code != http.StatusBadRequest {
		t.Errorf("zip bomb: got %d, want 400", rec.Code)
	}
}

func TestImporErrorStore(t *testing.T) {
	e := siapkan(t)
	e.store.gagal = fmt.Errorf("db mati: rahasia")
	rec, _ := e.kirimImpor(t, idOwner, buatXLSX(t, [][]sel{{"barcode", "nama", "harga_jual"}, {"1", "x", 1}}))
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "rahasia") {
		t.Errorf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestBacaXLSXInlineStringDanRichText(t *testing.T) {
	data := zipkan(t, map[string]string{
		"xl/workbook.xml":            `<workbook xmlns="x" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="a" r:id="rId9"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId9" Target="/xl/worksheets/s.xml"/></Relationships>`,
		"xl/sharedStrings.xml":       `<sst><si><r><t>Mi </t></r><r><t>Instan</t></r><rPh><t>abaikan</t></rPh></si></sst>`,
		"xl/worksheets/s.xml":        `<worksheet><sheetData><row r="2"><c r="B2" t="inlineStr"><is><t>inline</t></is></c><c t="s"><v>0</v></c><c r="E2" t="b"><v>1</v></c></row></sheetData></worksheet>`,
	})
	baris, err := bacaXLSX(data, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"", "inline", "Mi Instan", "", "TRUE"}
	if len(baris) != 1 || baris[0].Nomor != 2 || fmt.Sprint(baris[0].Sel) != fmt.Sprint(want) {
		t.Errorf("baris = %+v, want sel %q", baris, want)
	}
}
