package produk

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
)

// Pembaca .xlsx minimal (hanya pustaka standar): mengambil sheet pertama sebagai tabel teks.
// Rumus tidak dihitung ulang; yang dibaca adalah nilai tersimpan terakhir di berkas.

const (
	maksUkuranXML = 20 << 20 // batas hasil dekompresi per bagian zip, melawan zip bomb
	maksKolomXLSX = 50       // sel di kolom setelah ini diabaikan
)

var errXLSX = errors.New("berkas bukan .xlsx yang valid")

// barisXLSX adalah satu baris sheet; Nomor adalah nomor baris di Excel (mulai 1).
type barisXLSX struct {
	Nomor int
	Sel   []string
}

type xmlSI struct {
	T []string `xml:"t"`
	R []struct {
		T string `xml:"t"`
	} `xml:"r"`
}

type xmlSel struct {
	Ref  string `xml:"r,attr"`
	Tipe string `xml:"t,attr"`
	V    string `xml:"v"`
	IS   xmlSI  `xml:"is"`
}

type xmlBaris struct {
	Nomor int      `xml:"r,attr"`
	Sel   []xmlSel `xml:"c"`
}

func bacaBagian(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, errXLSX
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, maksUkuranXML+1))
	if err != nil || len(b) > maksUkuranXML {
		return nil, errXLSX
	}
	return b, nil
}

func (s xmlSI) teks() string {
	var sb strings.Builder
	for _, t := range s.T {
		sb.WriteString(t)
	}
	for _, r := range s.R {
		sb.WriteString(r.T)
	}
	return sb.String()
}

// kolomDariRef mengubah referensi sel seperti "C7" menjadi indeks kolom berbasis nol (C → 2).
func kolomDariRef(ref string) (int, bool) {
	n, ada := 0, false
	for _, c := range ref {
		switch {
		case c >= 'A' && c <= 'Z':
			n, ada = n*26+int(c-'A'+1), true
		case c >= 'a' && c <= 'z':
			n, ada = n*26+int(c-'a'+1), true
		default:
			return n - 1, ada && n > 0
		}
		if n > 1<<20 {
			return 0, false
		}
	}
	return n - 1, ada && n > 0
}

// bacaXLSX membaca sheet pertama. Lebih dari maksBaris baris tak kosong menghasilkan error.
func bacaXLSX(data []byte, maksBaris int) ([]barisXLSX, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, errXLSX
	}
	bagian := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		bagian[f.Name] = f
	}
	ambil := func(nama string) ([]byte, error) {
		f, ok := bagian[nama]
		if !ok {
			return nil, errXLSX
		}
		return bacaBagian(f)
	}

	pathSheet, err := cariSheetPertama(ambil)
	if err != nil {
		return nil, err
	}

	var bersama []string
	if f, ok := bagian["xl/sharedStrings.xml"]; ok {
		b, err := bacaBagian(f)
		if err != nil {
			return nil, err
		}
		d := xml.NewDecoder(bytes.NewReader(b))
		for {
			tok, err := d.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, errXLSX
			}
			if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "si" {
				var si xmlSI
				if err := d.DecodeElement(&si, &se); err != nil {
					return nil, errXLSX
				}
				bersama = append(bersama, si.teks())
			}
		}
	}

	b, err := ambil(pathSheet)
	if err != nil {
		return nil, err
	}
	d := xml.NewDecoder(bytes.NewReader(b))
	var out []barisXLSX
	urut := 0
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errXLSX
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "row" {
			continue
		}
		var xr xmlBaris
		if err := d.DecodeElement(&xr, &se); err != nil {
			return nil, errXLSX
		}
		urut++
		if xr.Nomor <= 0 {
			xr.Nomor = urut
		} else {
			urut = xr.Nomor
		}
		sel := []string{}
		kolom := 0
		for _, c := range xr.Sel {
			if k, ok := kolomDariRef(c.Ref); ok {
				kolom = k
			}
			if kolom >= maksKolomXLSX {
				kolom++
				continue
			}
			for len(sel) <= kolom {
				sel = append(sel, "")
			}
			sel[kolom] = nilaiSel(c, bersama)
			kolom++
		}
		if semuaKosong(sel) {
			continue
		}
		if len(out) >= maksBaris {
			return nil, fmt.Errorf("terlalu banyak baris, maksimal %d baris data", maksBaris-1)
		}
		out = append(out, barisXLSX{Nomor: xr.Nomor, Sel: sel})
	}
	return out, nil
}

func nilaiSel(c xmlSel, bersama []string) string {
	switch c.Tipe {
	case "s":
		i, err := strconv.Atoi(strings.TrimSpace(c.V))
		if err != nil || i < 0 || i >= len(bersama) {
			return ""
		}
		return bersama[i]
	case "inlineStr":
		return c.IS.teks()
	case "b":
		if strings.TrimSpace(c.V) == "1" {
			return "TRUE"
		}
		return "FALSE"
	case "e":
		return "#ERROR"
	}
	return strings.TrimSpace(c.V)
}

func semuaKosong(sel []string) bool {
	for _, s := range sel {
		if strings.TrimSpace(s) != "" {
			return false
		}
	}
	return true
}

// cariSheetPertama menelusuri xl/workbook.xml dan relasinya untuk menemukan berkas sheet pertama.
func cariSheetPertama(ambil func(string) ([]byte, error)) (string, error) {
	wb, err := ambil("xl/workbook.xml")
	if err != nil {
		return "", err
	}
	var buku struct {
		Sheet []struct {
			RID string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
		} `xml:"sheets>sheet"`
	}
	if err := xml.Unmarshal(wb, &buku); err != nil || len(buku.Sheet) == 0 {
		return "", errXLSX
	}
	rel, err := ambil("xl/_rels/workbook.xml.rels")
	if err != nil {
		return "", err
	}
	var rels struct {
		Rel []struct {
			ID     string `xml:"Id,attr"`
			Target string `xml:"Target,attr"`
		} `xml:"Relationship"`
	}
	if err := xml.Unmarshal(rel, &rels); err != nil {
		return "", errXLSX
	}
	for _, r := range rels.Rel {
		if r.ID != buku.Sheet[0].RID {
			continue
		}
		if strings.HasPrefix(r.Target, "/") {
			return strings.TrimPrefix(r.Target, "/"), nil
		}
		return path.Join("xl", r.Target), nil
	}
	return "", errXLSX
}
