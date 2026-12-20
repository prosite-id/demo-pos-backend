package auth

// Peran sama dengan nilai kolom pengguna.peran di migrasi.
type Peran string

const (
	PeranKasir      Peran = "kasir"
	PeranKepalaToko Peran = "kepala_toko"
	PeranOwner      Peran = "owner"
)

// Valid melaporkan apakah p salah satu dari tiga peran yang dikenal.
func (p Peran) Valid() bool {
	_, ok := izinPeran[p]
	return ok
}

// Izin adalah satu kemampuan yang diperiksa di endpoint.
type Izin string

const (
	// Kasir.
	IzinShiftBuka        Izin = "shift.buka"
	IzinShiftTutup       Izin = "shift.tutup"
	IzinTransaksiJual    Izin = "transaksi.jual"
	IzinTransaksiTahan   Izin = "transaksi.tahan"
	IzinStrukCetak       Izin = "struk.cetak"
	IzinPembatalanAjukan Izin = "pembatalan.ajukan"

	// Semua peran: mencari/membaca produk (tanpa harga beli; produk nonaktif hanya untuk Owner).
	IzinProdukLihat Izin = "produk.lihat"

	// Kepala Toko.
	IzinStokMasuk         Izin = "stok.masuk"
	IzinStokOpname        Izin = "stok.opname"
	IzinStokTransfer      Izin = "stok.transfer"
	IzinPembatalanSetujui Izin = "pembatalan.setujui"

	// Kepala Toko dan Owner: PO supplier per cabang (memuat harga beli). Penerimaan barang memakai IzinStokMasuk.
	IzinPembelianKelola Izin = "pembelian.kelola"

	// Owner.
	IzinSupplierKelola       Izin = "supplier.kelola"
	IzinDashboardSemuaCabang Izin = "dashboard.semua_cabang"
	IzinProdukKelola         Izin = "produk.kelola"
	IzinHargaKelola          Izin = "harga.kelola"
	IzinPromoKelola          Izin = "promo.kelola"
	IzinLaporanOmzet         Izin = "laporan.omzet"
	IzinLaporanHPP           Izin = "laporan.hpp"
	IzinLaporanLabaKotor     Izin = "laporan.laba_kotor"
)

// Sengaja TIDAK ada izin untuk Kasir menghapus transaksi atau mengubah harga manual:
// izin yang tidak terdaftar selalu ditolak (default-deny).
var izinPeran = map[Peran]map[Izin]bool{
	PeranKasir: setIzin(
		IzinShiftBuka, IzinShiftTutup, IzinTransaksiJual, IzinTransaksiTahan,
		IzinStrukCetak, IzinPembatalanAjukan, IzinProdukLihat,
	),
	PeranKepalaToko: setIzin(
		IzinStokMasuk, IzinStokOpname, IzinStokTransfer, IzinPembatalanSetujui, IzinProdukLihat,
		IzinPembelianKelola,
	),
	PeranOwner: setIzin(
		IzinDashboardSemuaCabang, IzinProdukKelola, IzinHargaKelola, IzinPromoKelola,
		IzinLaporanOmzet, IzinLaporanHPP, IzinLaporanLabaKotor,
		IzinPembatalanSetujui, IzinProdukLihat,
		IzinPembelianKelola, IzinSupplierKelola,
	),
}

func setIzin(daftar ...Izin) map[Izin]bool {
	m := make(map[Izin]bool, len(daftar))
	for _, i := range daftar {
		m[i] = true
	}
	return m
}

// Boleh melaporkan apakah peran p memegang izin i. Peran tidak dikenal tidak punya izin apa pun.
func (p Peran) Boleh(i Izin) bool {
	return izinPeran[p][i]
}

// Pengguna adalah baris tabel pengguna yang dibutuhkan lapisan autentikasi.
// Owner tidak terikat cabang (CabangID nil).
type Pengguna struct {
	ID            int64
	NamaPengguna  string
	NamaLengkap   string
	KataSandiHash string
	PinHash       string
	Peran         Peran
	CabangID      *int64
	Aktif         bool
}

// Boleh melaporkan apakah pengguna aktif dan perannya memegang izin i.
func (u *Pengguna) Boleh(i Izin) bool {
	return u != nil && u.Aktif && u.Peran.Boleh(i)
}

// BolehCabang melaporkan apakah pengguna boleh mengakses data cabang tertentu:
// Owner semua cabang, Kasir/Kepala Toko hanya cabangnya sendiri.
func (u *Pengguna) BolehCabang(cabangID int64) bool {
	if u == nil || !u.Aktif || !u.Peran.Valid() {
		return false
	}
	if u.Peran == PeranOwner {
		return true
	}
	return u.CabangID != nil && *u.CabangID == cabangID
}
