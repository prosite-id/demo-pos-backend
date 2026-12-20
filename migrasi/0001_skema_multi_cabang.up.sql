-- Skema multi-cabang POS Modern (PostgreSQL).
-- Uang: BIGINT rupiah (tanpa desimal). Jumlah barang: INTEGER. Waktu: TIMESTAMPTZ (UTC).
-- Setiap baris constraint/kolom ditulis satu baris agar mudah dicek oleh migrasi_test.go.

-- ---------------------------------------------------------------- organisasi

CREATE TABLE cabang (
    id BIGSERIAL PRIMARY KEY,
    kode TEXT NOT NULL UNIQUE,
    nama TEXT NOT NULL,
    alamat TEXT,
    aktif BOOLEAN NOT NULL DEFAULT TRUE,
    dibuat_pada TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Owner tidak terikat cabang (cabang_id NULL); Kasir dan Kepala Toko wajib punya cabang.
CREATE TABLE pengguna (
    id BIGSERIAL PRIMARY KEY,
    nama_pengguna TEXT NOT NULL UNIQUE,
    nama_lengkap TEXT NOT NULL,
    kata_sandi_hash TEXT NOT NULL,
    pin_hash TEXT,
    peran TEXT NOT NULL,
    cabang_id BIGINT REFERENCES cabang(id),
    aktif BOOLEAN NOT NULL DEFAULT TRUE,
    dibuat_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT pengguna_peran_valid CHECK (peran IN ('kasir', 'kepala_toko', 'owner')),
    CONSTRAINT pengguna_cabang_sesuai_peran CHECK (peran = 'owner' OR cabang_id IS NOT NULL),
    CONSTRAINT pengguna_pin_supervisor CHECK (peran <> 'kepala_toko' OR pin_hash IS NOT NULL)
);

CREATE TABLE terminal_kasir (
    id BIGSERIAL PRIMARY KEY,
    cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    nama TEXT NOT NULL,
    aktif BOOLEAN NOT NULL DEFAULT TRUE,
    UNIQUE (cabang_id, nama),
    UNIQUE (cabang_id, id)
);

CREATE TABLE shift (
    id BIGSERIAL PRIMARY KEY,
    cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    terminal_id BIGINT NOT NULL,
    kasir_id BIGINT NOT NULL REFERENCES pengguna(id),
    dibuka_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    ditutup_pada TIMESTAMPTZ,
    kas_awal BIGINT NOT NULL DEFAULT 0,
    kas_akhir BIGINT,
    FOREIGN KEY (cabang_id, terminal_id) REFERENCES terminal_kasir(cabang_id, id),
    UNIQUE (cabang_id, id),
    CONSTRAINT shift_kas_valid CHECK (kas_awal >= 0 AND (kas_akhir IS NULL OR kas_akhir >= 0)),
    CONSTRAINT shift_waktu_valid CHECK (ditutup_pada IS NULL OR ditutup_pada >= dibuka_pada)
);

-- Satu shift terbuka per terminal dan per kasir.
CREATE UNIQUE INDEX shift_terbuka_per_terminal ON shift (terminal_id) WHERE ditutup_pada IS NULL;
CREATE UNIQUE INDEX shift_terbuka_per_kasir ON shift (kasir_id) WHERE ditutup_pada IS NULL;

-- Penomoran dokumen per cabang/jenis/hari (TRX-SDA-0512-038, PO-2505-007, dst.).
-- Diperbarui atomik dalam transaksi yang sama dengan pembuatan dokumen.
CREATE TABLE urutan_dokumen (
    cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    jenis TEXT NOT NULL,
    tanggal DATE NOT NULL,
    terakhir INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (cabang_id, jenis, tanggal),
    CONSTRAINT urutan_jenis_valid CHECK (jenis IN ('transaksi', 'po', 'transfer', 'opname')),
    CONSTRAINT urutan_terakhir_valid CHECK (terakhir >= 0)
);

-- ---------------------------------------------------------------- produk & stok

-- Master produk dikelola Owner dan berlaku untuk semua cabang.
-- harga_beli = harga beli terakhir (diperbarui saat penerimaan barang).
CREATE TABLE produk (
    id BIGSERIAL PRIMARY KEY,
    barcode TEXT NOT NULL UNIQUE,
    nama TEXT NOT NULL,
    satuan TEXT NOT NULL DEFAULT 'pcs',
    harga_beli BIGINT NOT NULL DEFAULT 0,
    harga_jual BIGINT NOT NULL,
    aktif BOOLEAN NOT NULL DEFAULT TRUE,
    dibuat_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    diubah_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT produk_harga_valid CHECK (harga_beli >= 0 AND harga_jual >= 0)
);

CREATE INDEX produk_nama ON produk (lower(nama));

-- Saldo stok per cabang. harga_jual NULL = pakai harga master.
-- Saldo hanya boleh berubah bersamaan dengan satu baris mutasi_stok.
CREATE TABLE produk_cabang (
    cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    produk_id BIGINT NOT NULL REFERENCES produk(id),
    stok INTEGER NOT NULL DEFAULT 0,
    stok_minimum INTEGER NOT NULL DEFAULT 0,
    harga_jual BIGINT,
    PRIMARY KEY (cabang_id, produk_id),
    CONSTRAINT produk_cabang_stok_valid CHECK (stok >= 0 AND stok_minimum >= 0),
    CONSTRAINT produk_cabang_harga_valid CHECK (harga_jual IS NULL OR harga_jual >= 0)
);

-- Dasar peringatan stok di bawah minimum.
CREATE INDEX produk_cabang_stok_rendah ON produk_cabang (cabang_id) WHERE stok < stok_minimum;

-- cabang_id NULL = promo berlaku di semua cabang.
CREATE TABLE promo (
    id BIGSERIAL PRIMARY KEY,
    nama TEXT NOT NULL,
    produk_id BIGINT NOT NULL REFERENCES produk(id),
    cabang_id BIGINT REFERENCES cabang(id),
    tipe TEXT NOT NULL,
    nilai BIGINT NOT NULL,
    mulai DATE NOT NULL,
    selesai DATE NOT NULL,
    aktif BOOLEAN NOT NULL DEFAULT TRUE,
    CONSTRAINT promo_tipe_valid CHECK (tipe IN ('persen', 'nominal')),
    CONSTRAINT promo_nilai_valid CHECK (nilai > 0 AND (tipe <> 'persen' OR nilai <= 100)),
    CONSTRAINT promo_periode_valid CHECK (selesai >= mulai)
);

CREATE INDEX promo_produk_periode ON promo (produk_id, mulai, selesai);

-- ---------------------------------------------------------------- pembelian

CREATE TABLE supplier (
    id BIGSERIAL PRIMARY KEY,
    nama TEXT NOT NULL,
    telepon TEXT,
    alamat TEXT,
    aktif BOOLEAN NOT NULL DEFAULT TRUE
);

-- cabang_id = cabang yang akan menerima barang.
CREATE TABLE purchase_order (
    id BIGSERIAL PRIMARY KEY,
    cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    nomor TEXT NOT NULL,
    supplier_id BIGINT NOT NULL REFERENCES supplier(id),
    tanggal DATE NOT NULL,
    status TEXT NOT NULL DEFAULT 'menunggu',
    total BIGINT NOT NULL DEFAULT 0,
    dibuat_oleh BIGINT NOT NULL REFERENCES pengguna(id),
    dibuat_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (nomor),
    UNIQUE (cabang_id, id),
    CONSTRAINT po_status_valid CHECK (status IN ('menunggu', 'diterima_sebagian', 'diterima', 'batal')),
    CONSTRAINT po_total_valid CHECK (total >= 0)
);

CREATE TABLE po_item (
    id BIGSERIAL PRIMARY KEY,
    po_id BIGINT NOT NULL REFERENCES purchase_order(id),
    produk_id BIGINT NOT NULL REFERENCES produk(id),
    qty INTEGER NOT NULL,
    harga_beli BIGINT NOT NULL,
    qty_diterima INTEGER NOT NULL DEFAULT 0,
    UNIQUE (po_id, produk_id),
    CONSTRAINT po_item_valid CHECK (qty > 0 AND harga_beli >= 0 AND qty_diterima >= 0 AND qty_diterima <= qty)
);

CREATE TABLE penerimaan_barang (
    id BIGSERIAL PRIMARY KEY,
    po_id BIGINT NOT NULL REFERENCES purchase_order(id),
    cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    diterima_oleh BIGINT NOT NULL REFERENCES pengguna(id),
    diterima_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    catatan TEXT,
    FOREIGN KEY (cabang_id, po_id) REFERENCES purchase_order(cabang_id, id)
);

-- harga_beli di sini yang menjadi harga beli terakhir produk.
CREATE TABLE penerimaan_item (
    id BIGSERIAL PRIMARY KEY,
    penerimaan_id BIGINT NOT NULL REFERENCES penerimaan_barang(id),
    po_item_id BIGINT NOT NULL REFERENCES po_item(id),
    produk_id BIGINT NOT NULL REFERENCES produk(id),
    qty INTEGER NOT NULL,
    harga_beli BIGINT NOT NULL,
    UNIQUE (penerimaan_id, po_item_id),
    CONSTRAINT penerimaan_item_valid CHECK (qty > 0 AND harga_beli >= 0)
);

-- ---------------------------------------------------------------- transfer & opname

-- Alur: dikirim (stok cabang asal berkurang) -> diterima (stok cabang tujuan bertambah).
CREATE TABLE transfer_stok (
    id BIGSERIAL PRIMARY KEY,
    nomor TEXT NOT NULL UNIQUE,
    dari_cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    ke_cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    status TEXT NOT NULL DEFAULT 'dikirim',
    dikirim_oleh BIGINT NOT NULL REFERENCES pengguna(id),
    dikirim_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    diterima_oleh BIGINT REFERENCES pengguna(id),
    diterima_pada TIMESTAMPTZ,
    catatan TEXT,
    CONSTRAINT transfer_cabang_beda CHECK (dari_cabang_id <> ke_cabang_id),
    CONSTRAINT transfer_status_valid CHECK (status IN ('dikirim', 'diterima', 'batal')),
    CONSTRAINT transfer_penerima_sesuai_status CHECK ((status = 'diterima') = (diterima_oleh IS NOT NULL AND diterima_pada IS NOT NULL))
);

CREATE INDEX transfer_stok_tujuan ON transfer_stok (ke_cabang_id, status);

CREATE TABLE transfer_stok_item (
    id BIGSERIAL PRIMARY KEY,
    transfer_id BIGINT NOT NULL REFERENCES transfer_stok(id),
    produk_id BIGINT NOT NULL REFERENCES produk(id),
    qty_kirim INTEGER NOT NULL,
    qty_terima INTEGER,
    UNIQUE (transfer_id, produk_id),
    CONSTRAINT transfer_item_valid CHECK (qty_kirim > 0 AND (qty_terima IS NULL OR qty_terima >= 0))
);

CREATE TABLE stok_opname (
    id BIGSERIAL PRIMARY KEY,
    nomor TEXT NOT NULL UNIQUE,
    cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    tanggal DATE NOT NULL,
    dibuat_oleh BIGINT NOT NULL REFERENCES pengguna(id),
    dibuat_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    catatan TEXT
);

CREATE TABLE stok_opname_item (
    id BIGSERIAL PRIMARY KEY,
    opname_id BIGINT NOT NULL REFERENCES stok_opname(id),
    produk_id BIGINT NOT NULL REFERENCES produk(id),
    stok_sistem INTEGER NOT NULL,
    stok_fisik INTEGER NOT NULL,
    selisih INTEGER GENERATED ALWAYS AS (stok_fisik - stok_sistem) STORED,
    UNIQUE (opname_id, produk_id),
    CONSTRAINT opname_item_valid CHECK (stok_sistem >= 0 AND stok_fisik >= 0)
);

-- ---------------------------------------------------------------- penjualan

-- Status: ditahan (hold) -> selesai -> void/refund (hanya lewat permintaan_pembatalan).
-- nomor diberikan saat transaksi dibayar; transaksi ditahan memakai kode_tahan (HOLD-01).
CREATE TABLE transaksi (
    id BIGSERIAL PRIMARY KEY,
    cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    nomor TEXT,
    kode_tahan TEXT,
    shift_id BIGINT NOT NULL,
    kasir_id BIGINT NOT NULL REFERENCES pengguna(id),
    status TEXT NOT NULL DEFAULT 'ditahan',
    subtotal BIGINT NOT NULL DEFAULT 0,
    diskon BIGINT NOT NULL DEFAULT 0,
    total BIGINT NOT NULL DEFAULT 0,
    ukuran_struk TEXT,
    dibuat_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    dibayar_pada TIMESTAMPTZ,
    FOREIGN KEY (cabang_id, shift_id) REFERENCES shift(cabang_id, id),
    UNIQUE (cabang_id, nomor),
    UNIQUE (cabang_id, id),
    CONSTRAINT transaksi_status_valid CHECK (status IN ('ditahan', 'selesai', 'void', 'refund')),
    CONSTRAINT transaksi_nomor_wajib CHECK (status = 'ditahan' OR (nomor IS NOT NULL AND dibayar_pada IS NOT NULL)),
    CONSTRAINT transaksi_total_valid CHECK (subtotal >= 0 AND diskon >= 0 AND diskon <= subtotal AND total = subtotal - diskon),
    CONSTRAINT transaksi_struk_valid CHECK (ukuran_struk IS NULL OR ukuran_struk IN ('58mm', '80mm'))
);

CREATE INDEX transaksi_laporan ON transaksi (cabang_id, dibayar_pada) WHERE status <> 'ditahan';
CREATE INDEX transaksi_shift ON transaksi (shift_id);

-- harga_jual dan harga_beli adalah snapshot saat transaksi: HPP = SUM(qty * harga_beli),
-- laba kotor = SUM(subtotal_item) - HPP, sehingga laporan lama tidak berubah saat harga berubah.
CREATE TABLE transaksi_item (
    id BIGSERIAL PRIMARY KEY,
    transaksi_id BIGINT NOT NULL REFERENCES transaksi(id),
    produk_id BIGINT NOT NULL REFERENCES produk(id),
    promo_id BIGINT REFERENCES promo(id),
    qty INTEGER NOT NULL,
    harga_jual BIGINT NOT NULL,
    harga_beli BIGINT NOT NULL,
    diskon BIGINT NOT NULL DEFAULT 0,
    UNIQUE (transaksi_id, produk_id),
    CONSTRAINT transaksi_item_valid CHECK (qty > 0 AND harga_jual >= 0 AND harga_beli >= 0 AND diskon >= 0 AND diskon <= qty * harga_jual)
);

CREATE INDEX transaksi_item_produk ON transaksi_item (produk_id);

-- Kartu/QRIS via EDC dicatat manual: nominal + nomor referensi (wajib untuk 'edc').
-- nominal = uang yang diterima; kembalian hanya untuk tunai.
CREATE TABLE pembayaran (
    id BIGSERIAL PRIMARY KEY,
    transaksi_id BIGINT NOT NULL REFERENCES transaksi(id),
    metode TEXT NOT NULL,
    nominal BIGINT NOT NULL,
    kembalian BIGINT NOT NULL DEFAULT 0,
    no_referensi TEXT,
    dibuat_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT pembayaran_metode_valid CHECK (metode IN ('tunai', 'qris', 'transfer', 'edc')),
    CONSTRAINT pembayaran_nominal_valid CHECK (nominal > 0 AND kembalian >= 0 AND kembalian <= nominal),
    CONSTRAINT pembayaran_kembalian_tunai CHECK (metode = 'tunai' OR kembalian = 0),
    CONSTRAINT pembayaran_referensi_edc CHECK (metode <> 'edc' OR (no_referensi IS NOT NULL AND no_referensi <> ''))
);

CREATE INDEX pembayaran_transaksi ON pembayaran (transaksi_id);

-- Kasir hanya mengajukan; keputusan oleh supervisor (Kepala Toko/Owner) dengan PIN atau akun sendiri.
-- Pengecekan peran supervisor dilakukan di lapisan aplikasi.
CREATE TABLE permintaan_pembatalan (
    id BIGSERIAL PRIMARY KEY,
    transaksi_id BIGINT NOT NULL REFERENCES transaksi(id),
    jenis TEXT NOT NULL,
    nominal BIGINT NOT NULL,
    alasan TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'menunggu',
    diminta_oleh BIGINT NOT NULL REFERENCES pengguna(id),
    diminta_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    diputuskan_oleh BIGINT REFERENCES pengguna(id),
    diputuskan_pada TIMESTAMPTZ,
    catatan_keputusan TEXT,
    CONSTRAINT pembatalan_jenis_valid CHECK (jenis IN ('void', 'refund')),
    CONSTRAINT pembatalan_status_valid CHECK (status IN ('menunggu', 'disetujui', 'ditolak')),
    CONSTRAINT pembatalan_nominal_valid CHECK (nominal > 0),
    CONSTRAINT pembatalan_keputusan_sesuai_status CHECK ((status = 'menunggu') = (diputuskan_oleh IS NULL AND diputuskan_pada IS NULL)),
    CONSTRAINT pembatalan_bukan_diri_sendiri CHECK (diputuskan_oleh IS NULL OR diputuskan_oleh <> diminta_oleh)
);

CREATE UNIQUE INDEX pembatalan_satu_menunggu ON permintaan_pembatalan (transaksi_id) WHERE status = 'menunggu';

-- ---------------------------------------------------------------- mutasi stok

-- Buku besar stok (append-only): setiap perubahan produk_cabang.stok tercatat di sini.
-- qty bertanda (+ masuk, - keluar); stok_setelah = saldo produk_cabang setelah mutasi.
-- referensi_tipe/referensi_id menunjuk dokumen sumber (transaksi, penerimaan_barang, transfer_stok, stok_opname).
CREATE TABLE mutasi_stok (
    id BIGSERIAL PRIMARY KEY,
    cabang_id BIGINT NOT NULL,
    produk_id BIGINT NOT NULL,
    jenis TEXT NOT NULL,
    qty INTEGER NOT NULL,
    stok_setelah INTEGER NOT NULL,
    referensi_tipe TEXT,
    referensi_id BIGINT,
    catatan TEXT,
    dibuat_oleh BIGINT NOT NULL REFERENCES pengguna(id),
    dibuat_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (cabang_id, produk_id) REFERENCES produk_cabang(cabang_id, produk_id),
    CONSTRAINT mutasi_jenis_valid CHECK (jenis IN ('stok_masuk', 'penerimaan_po', 'transfer_keluar', 'transfer_masuk', 'opname', 'penjualan', 'pembatalan_penjualan', 'koreksi')),
    CONSTRAINT mutasi_qty_valid CHECK (qty <> 0 AND stok_setelah >= 0),
    CONSTRAINT mutasi_arah_valid CHECK ((jenis IN ('penjualan', 'transfer_keluar') AND qty < 0) OR (jenis IN ('stok_masuk', 'penerimaan_po', 'transfer_masuk', 'pembatalan_penjualan') AND qty > 0) OR jenis IN ('opname', 'koreksi')),
    CONSTRAINT mutasi_referensi_lengkap CHECK ((referensi_tipe IS NULL) = (referensi_id IS NULL)),
    CONSTRAINT mutasi_referensi_valid CHECK (referensi_tipe IS NULL OR referensi_tipe IN ('transaksi', 'penerimaan_barang', 'transfer_stok', 'stok_opname'))
);

CREATE INDEX mutasi_stok_riwayat ON mutasi_stok (cabang_id, produk_id, dibuat_pada);
-- Mencegah dokumen sumber yang sama memposting mutasi ganda untuk produk/cabang/jenis yang sama.
CREATE UNIQUE INDEX mutasi_stok_tanpa_ganda ON mutasi_stok (jenis, referensi_tipe, referensi_id, cabang_id, produk_id) WHERE referensi_id IS NOT NULL;
