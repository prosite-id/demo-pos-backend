package produk

import (
	"errors"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// Impor produk dari Excel: POST /api/produk/impor (multipart/form-data, field "berkas", .xlsx).
//
// Baris pertama sheet pertama adalah header. Kolom wajib: barcode, nama, harga_jual. Kolom opsional:
// satuan (bawaan "pcs"), harga_beli (bawaan 0), stok_minimum (bawaan 0). Kolom lain ditolak agar salah
// ketik header tidak diam-diam menjadi nilai bawaan. Impor bersifat semua-atau-tidak-sama-sekali:
// satu baris salah (atau barcode sudah dipakai) membatalkan seluruh impor.
const (
	maksBerkasImpor = 5 << 20
	maksBarisImpor  = 1000 // baris data, di luar header
	maksKesalahan   = 100  // jumlah kesalahan yang dirinci di respons
)

var angkaIlmiah = regexp.MustCompile(`^\d+(\.\d+)?[eE][+-]?\d+$`)

var kolomImpor = map[string]bool{"barcode": true, "nama": true, "satuan": true, "harga_beli": true, "harga_jual": true, "stok_minimum": true}

// KesalahanImpor menunjuk satu sel/baris bermasalah. Baris adalah nomor baris di Excel.
type KesalahanImpor struct {
	Baris int    `json:"baris"`
	Kolom string `json:"kolom,omitempty"`
	Pesan string `json:"pesan"`
}

func tulisKesalahanImpor(w http.ResponseWriter, status int, pesan string, ks []KesalahanImpor) {
	total := len(ks)
	if total > maksKesalahan {
		ks = ks[:maksKesalahan]
	}
	tulisJSON(w, status, map[string]any{"error": pesan, "kesalahan": ks, "jumlah_kesalahan": total})
}

// angkaBulat membaca sel angka Excel ("3500", "3500.0", "3,5E3") sebagai bilangan bulat.
func angkaBulat(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, true
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) || math.Abs(f) > 1e15 {
		return 0, false
	}
	return int64(f), true
}

// barisKeBaru memvalidasi satu baris dengan aturan yang sama seperti POST /api/produk.
func barisKeBaru(sel []string, kolom map[string]int) (Baru, []KesalahanImpor) {
	var (
		b  Baru
		ks []KesalahanImpor
	)
	nilai := func(k string) string {
		if i, ok := kolom[k]; ok && i < len(sel) {
			return strings.TrimSpace(sel[i])
		}
		return ""
	}
	gagal := func(k, pesan string) { ks = append(ks, KesalahanImpor{Kolom: k, Pesan: pesan}) }
	angka := func(k string, wajib bool) (int64, bool) {
		v := nilai(k)
		if v == "" {
			if wajib {
				gagal(k, k+" wajib diisi")
				return 0, false
			}
			return 0, true
		}
		n, ok := angkaBulat(v)
		if !ok {
			gagal(k, k+" harus bilangan bulat")
		}
		return n, ok
	}

	raw := nilai("barcode")
	// Barcode yang disimpan Excel sebagai angka panjang berbentuk eksponen (8.99E+12) sudah kehilangan digit.
	if angkaIlmiah.MatchString(raw) {
		gagal("barcode", "barcode tampak disimpan sebagai angka ilmiah; format kolom sebagai teks")
	} else if v, pesan := validBarcode(raw); pesan != "" {
		gagal("barcode", pesan)
	} else {
		b.Barcode = v
	}
	if v, pesan := validTeks(nilai("nama"), "nama", maksNama); pesan != "" {
		gagal("nama", pesan)
	} else {
		b.Nama = v
	}
	satuan := nilai("satuan")
	if satuan == "" {
		satuan = "pcs"
	}
	if v, pesan := validTeks(satuan, "satuan", maksSatuan); pesan != "" {
		gagal("satuan", pesan)
	} else {
		b.Satuan = v
	}
	if n, ok := angka("harga_beli", false); ok {
		if pesan := validHarga(n, "harga_beli"); pesan != "" {
			gagal("harga_beli", pesan)
		}
		b.HargaBeli = n
	}
	if n, ok := angka("harga_jual", true); ok {
		if pesan := validHarga(n, "harga_jual"); pesan != "" {
			gagal("harga_jual", pesan)
		}
		b.HargaJual = n
	}
	if n, ok := angka("stok_minimum", false); ok {
		if pesan := validStokMin(n); pesan != "" {
			gagal("stok_minimum", pesan)
		}
		b.StokMinimum = int(n)
	}
	return b, ks
}

// petaKolom memetakan nama header (huruf kecil, spasi → "_") ke indeks kolom.
func petaKolom(header []string) (map[string]int, string) {
	kolom := map[string]int{}
	var tak []string
	for i, h := range header {
		h = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(h)), " ", "_")
		switch {
		case h == "":
		case !kolomImpor[h]:
			tak = append(tak, h)
		default:
			if _, dua := kolom[h]; dua {
				return nil, "kolom header ganda: " + h
			}
			kolom[h] = i
		}
	}
	if len(tak) > 0 {
		return nil, "kolom tidak dikenal: " + strings.Join(tak, ", ") + " (kolom yang boleh: barcode, nama, satuan, harga_beli, harga_jual, stok_minimum)"
	}
	for _, k := range []string{"barcode", "nama", "harga_jual"} {
		if _, ok := kolom[k]; !ok {
			return nil, "kolom wajib tidak ada di header: " + k
		}
	}
	return kolom, ""
}

func (h *handler) impor(w http.ResponseWriter, r *http.Request) {
	if !bolehHarga(r) {
		tulisError(w, http.StatusForbidden, "peran Anda tidak berhak mengatur harga")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maksBerkasImpor+(256<<10))
	if err := r.ParseMultipartForm(maksBerkasImpor + (256 << 10)); err != nil {
		var batas *http.MaxBytesError
		if errors.As(err, &batas) {
			tulisError(w, http.StatusRequestEntityTooLarge, "berkas terlalu besar, maksimal 5 MB")
			return
		}
		tulisError(w, http.StatusBadRequest, "body harus multipart/form-data dengan field berkas")
		return
	}
	defer r.MultipartForm.RemoveAll() //nolint:errcheck // pembersihan best-effort
	f, _, err := r.FormFile("berkas")
	if err != nil {
		tulisError(w, http.StatusBadRequest, "field berkas (.xlsx) wajib diisi")
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maksBerkasImpor+1))
	if err != nil || len(data) > maksBerkasImpor {
		tulisError(w, http.StatusRequestEntityTooLarge, "berkas terlalu besar, maksimal 5 MB")
		return
	}

	baris, err := bacaXLSX(data, maksBarisImpor+1)
	if err != nil {
		tulisError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(baris) < 2 {
		tulisError(w, http.StatusBadRequest, "berkas tidak berisi baris data di bawah header")
		return
	}
	kolom, pesan := petaKolom(baris[0].Sel)
	if pesan != "" {
		tulisError(w, http.StatusBadRequest, pesan)
		return
	}

	var (
		daftar  []Baru
		ks      []KesalahanImpor
		barisDi = map[string]int{} // barcode → nomor baris Excel
	)
	for _, br := range baris[1:] {
		b, kesalahan := barisKeBaru(br.Sel, kolom)
		if len(kesalahan) == 0 {
			if awal, ada := barisDi[b.Barcode]; ada {
				kesalahan = []KesalahanImpor{{Kolom: "barcode", Pesan: "barcode kembar dengan baris " + strconv.Itoa(awal)}}
			} else {
				barisDi[b.Barcode] = br.Nomor
			}
		}
		for _, k := range kesalahan {
			k.Baris = br.Nomor
			ks = append(ks, k)
		}
		daftar = append(daftar, b)
	}
	if len(ks) > 0 {
		tulisKesalahanImpor(w, http.StatusUnprocessableEntity, "impor dibatalkan: ada baris yang tidak valid", ks)
		return
	}

	kembar, err := h.s.BuatBanyak(r.Context(), daftar)
	if err != nil {
		tulisErrorStore(w, err)
		return
	}
	if len(kembar) > 0 {
		for _, bc := range kembar {
			ks = append(ks, KesalahanImpor{Baris: barisDi[bc], Kolom: "barcode", Pesan: "barcode sudah dipakai produk lain"})
		}
		tulisKesalahanImpor(w, http.StatusConflict, "impor dibatalkan: barcode sudah dipakai", ks)
		return
	}
	tulisJSON(w, http.StatusCreated, map[string]int{"diimpor": len(daftar)})
}
