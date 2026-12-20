-- Skema multi-cabang POS Modern (PostgreSQL 11+).
-- Uang: BIGINT rupiah (tanpa desimal). Jumlah barang: INTEGER. Waktu: TIMESTAMPTZ (UTC).
-- Setiap baris constraint/kolom ditulis satu baris agar mudah dicek oleh migrasi_test.go.
--
-- Kewajiban lapisan aplikasi (tidak bisa/tidak dijaga oleh skema):
--  1. Saldo produk_cabang.stok hanya diubah dalam transaksi DB yang SAMA dengan INSERT mutasi_stok
--     (SELECT ... FOR UPDATE pada baris produk_cabang; stok_setelah = saldo baru).
--     Akun DB aplikasi sebaiknya tidak diberi hak UPDATE/DELETE/TRUNCATE pada mutasi_stok
--     (trigger di bawah menjadi lapis kedua).
--  2. Transaksi: transisi status hanya ditahan -> selesai -> void/refund; saat selesai,
--     SUM(pembayaran.nominal - kembalian) harus sama dengan transaksi.total.
--  3. Pembatalan: hanya pembatalan PENUH per transaksi (satu permintaan disetujui per transaksi,
--     dijaga indeks); nominal harus <= transaksi.total; pemutus harus berperan kepala_toko/owner.
--  4. Promo: promo.cabang_id harus NULL atau sama dengan cabang transaksi; periode promo harus
--     mencakup tanggal transaksi. Kecocokan promo dengan produk dijaga FK.
--  5. Transfer: qty_terima/stok kedua cabang diposting saat konfirmasi terima.
--  6. Pengguna Owner tidak terikat cabang; kolom dibuat_oleh/diterima_oleh/dikirim_oleh
--     boleh Owner, jadi tidak dikunci ke cabang. Kasir/Kepala Toko dikunci lewat shift/transaksi.
--  7. Format nomor dokumen (kode = cabang.kode, periode = urutan_dokumen.periode):
--       transaksi TRX-{kode}-{YYMMDD}-{urut}   PO  PO-{kode}-{YYMM}-{urut}
--       transfer  TRF-{kode}-{YYMM}-{urut}     opname OPN-{kode}-{YYMM}-{urut}
--     Transfer dihitung pada cabang asal. Nomor unik per cabang (cabang_id, nomor).

-- ---------------------------------------------------------------- organisasi

CREATE TABLE cabang (
    id BIGSERIAL PRIMARY KEY,
    kode TEXT NOT NULL UNIQUE,
    nama TEXT NOT NULL,
    alamat TEXT,
    aktif BOOLEAN NOT NULL DEFAULT TRUE,
    dibuat_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT cabang_kode_panjang CHECK (char_length(kode) BETWEEN 1 AND 10),
    CONSTRAINT cabang_nama_panjang CHECK (char_length(nama) BETWEEN 1 AND 150),
    CONSTRAINT cabang_alamat_panjang CHECK (char_length(alamat) <= 500)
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
    UNIQUE (cabang_id, id),
    CONSTRAINT pengguna_peran_valid CHECK (peran IN ('kasir', 'kepala_toko', 'owner')),
    CONSTRAINT pengguna_cabang_sesuai_peran CHECK (peran = 'owner' OR cabang_id IS NOT NULL),
    CONSTRAINT pengguna_pin_supervisor CHECK (peran <> 'kepala_toko' OR pin_hash IS NOT NULL),
    CONSTRAINT pengguna_nama_pengguna_panjang CHECK (char_length(nama_pengguna) BETWEEN 3 AND 50),
    CONSTRAINT pengguna_nama_lengkap_panjang CHECK (char_length(nama_lengkap) BETWEEN 1 AND 150),
    CONSTRAINT pengguna_sandi_panjang CHECK (char_length(kata_sandi_hash) BETWEEN 1 AND 255),
    CONSTRAINT pengguna_pin_panjang CHECK (char_length(pin_hash) BETWEEN 1 AND 255)
);

CREATE TABLE terminal_kasir (
    id BIGSERIAL PRIMARY KEY,
    cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    nama TEXT NOT NULL,
    aktif BOOLEAN NOT NULL DEFAULT TRUE,
    UNIQUE (cabang_id, nama),
    UNIQUE (cabang_id, id),
    CONSTRAINT terminal_nama_panjang CHECK (char_length(nama) BETWEEN 1 AND 50)
);

-- Kasir shift harus pengguna dari cabang yang sama (FK komposit ke pengguna).
CREATE TABLE shift (
    id BIGSERIAL PRIMARY KEY,
    cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    terminal_id BIGINT NOT NULL,
    kasir_id BIGINT NOT NULL,
    dibuka_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    ditutup_pada TIMESTAMPTZ,
    kas_awal BIGINT NOT NULL DEFAULT 0,
    kas_akhir BIGINT,
    FOREIGN KEY (cabang_id, terminal_id) REFERENCES terminal_kasir(cabang_id, id),
    FOREIGN KEY (cabang_id, kasir_id) REFERENCES pengguna(cabang_id, id),
    UNIQUE (cabang_id, id),
    UNIQUE (cabang_id, id, kasir_id),
    CONSTRAINT shift_kas_valid CHECK (kas_awal >= 0 AND (kas_akhir IS NULL OR kas_akhir >= 0)),
    CONSTRAINT shift_waktu_valid CHECK (ditutup_pada IS NULL OR ditutup_pada >= dibuka_pada)
);

-- Satu shift terbuka per terminal dan per kasir.
CREATE UNIQUE INDEX shift_terbuka_per_terminal ON shift (terminal_id) WHERE ditutup_pada IS NULL;
CREATE UNIQUE INDEX shift_terbuka_per_kasir ON shift (kasir_id) WHERE ditutup_pada IS NULL;

-- Penghitung nomor dokumen per cabang/jenis/periode; diperbarui atomik dalam transaksi yang sama
-- dengan pembuatan dokumen. periode: 'YYMMDD' untuk transaksi, 'YYMM' untuk po/transfer/opname.
CREATE TABLE urutan_dokumen (
    cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    jenis TEXT NOT NULL,
    periode TEXT NOT NULL,
    terakhir INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (cabang_id, jenis, periode),
    CONSTRAINT urutan_jenis_valid CHECK (jenis IN ('transaksi', 'po', 'transfer', 'opname')),
    CONSTRAINT urutan_periode_valid CHECK ((jenis = 'transaksi' AND periode ~ '^[0-9]{6}$') OR (jenis <> 'transaksi' AND periode ~ '^[0-9]{4}$')),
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
    CONSTRAINT produk_harga_valid CHECK (harga_beli >= 0 AND harga_jual >= 0),
    CONSTRAINT produk_barcode_panjang CHECK (char_length(barcode) BETWEEN 1 AND 50),
    CONSTRAINT produk_nama_panjang CHECK (char_length(nama) BETWEEN 1 AND 200),
    CONSTRAINT produk_satuan_panjang CHECK (char_length(satuan) BETWEEN 1 AND 20)
);

CREATE INDEX produk_nama ON produk (lower(nama));

-- Saldo stok per cabang. harga_jual NULL = pakai harga master.
-- Saldo hanya boleh berubah bersamaan dengan satu baris mutasi_stok (lihat kewajiban aplikasi no. 1).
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
    UNIQUE (id, produk_id),
    CONSTRAINT promo_tipe_valid CHECK (tipe IN ('persen', 'nominal')),
    CONSTRAINT promo_nilai_valid CHECK (nilai > 0 AND (tipe <> 'persen' OR nilai <= 100)),
    CONSTRAINT promo_periode_valid CHECK (selesai >= mulai),
    CONSTRAINT promo_nama_panjang CHECK (char_length(nama) BETWEEN 1 AND 150)
);

CREATE INDEX promo_produk_periode ON promo (produk_id, mulai, selesai);

-- ---------------------------------------------------------------- pembelian

CREATE TABLE supplier (
    id BIGSERIAL PRIMARY KEY,
    nama TEXT NOT NULL,
    telepon TEXT,
    alamat TEXT,
    aktif BOOLEAN NOT NULL DEFAULT TRUE,
    CONSTRAINT supplier_nama_panjang CHECK (char_length(nama) BETWEEN 1 AND 150),
    CONSTRAINT supplier_telepon_panjang CHECK (char_length(telepon) <= 30),
    CONSTRAINT supplier_alamat_panjang CHECK (char_length(alamat) <= 500)
);

-- cabang_id = cabang yang akan menerima barang. Nomor unik per cabang.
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
    UNIQUE (cabang_id, nomor),
    UNIQUE (cabang_id, id),
    CONSTRAINT po_status_valid CHECK (status IN ('menunggu', 'diterima_sebagian', 'diterima', 'batal')),
    CONSTRAINT po_total_valid CHECK (total >= 0),
    CONSTRAINT po_nomor_panjang CHECK (char_length(nomor) BETWEEN 1 AND 40)
);

CREATE TABLE po_item (
    id BIGSERIAL PRIMARY KEY,
    po_id BIGINT NOT NULL REFERENCES purchase_order(id),
    produk_id BIGINT NOT NULL REFERENCES produk(id),
    qty INTEGER NOT NULL,
    harga_beli BIGINT NOT NULL,
    qty_diterima INTEGER NOT NULL DEFAULT 0,
    UNIQUE (po_id, produk_id),
    UNIQUE (id, po_id, produk_id),
    CONSTRAINT po_item_valid CHECK (qty > 0 AND harga_beli >= 0 AND qty_diterima >= 0 AND qty_diterima <= qty)
);

CREATE TABLE penerimaan_barang (
    id BIGSERIAL PRIMARY KEY,
    po_id BIGINT NOT NULL REFERENCES purchase_order(id),
    cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    diterima_oleh BIGINT NOT NULL REFERENCES pengguna(id),
    diterima_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    catatan TEXT,
    FOREIGN KEY (cabang_id, po_id) REFERENCES purchase_order(cabang_id, id),
    UNIQUE (id, po_id),
    UNIQUE (cabang_id, id),
    CONSTRAINT penerimaan_catatan_panjang CHECK (char_length(catatan) <= 500)
);

-- po_id disalin agar FK komposit memastikan item PO dan penerimaan berasal dari PO yang sama,
-- dan produk_id otomatis sama dengan produk po_item.
-- harga_beli di sini yang menjadi harga beli terakhir produk.
CREATE TABLE penerimaan_item (
    id BIGSERIAL PRIMARY KEY,
    penerimaan_id BIGINT NOT NULL,
    po_id BIGINT NOT NULL,
    po_item_id BIGINT NOT NULL,
    produk_id BIGINT NOT NULL,
    qty INTEGER NOT NULL,
    harga_beli BIGINT NOT NULL,
    FOREIGN KEY (penerimaan_id, po_id) REFERENCES penerimaan_barang(id, po_id),
    FOREIGN KEY (po_item_id, po_id, produk_id) REFERENCES po_item(id, po_id, produk_id),
    UNIQUE (penerimaan_id, po_item_id),
    CONSTRAINT penerimaan_item_valid CHECK (qty > 0 AND harga_beli >= 0)
);

-- ---------------------------------------------------------------- transfer & opname

-- Alur: dikirim (stok cabang asal berkurang) -> diterima (stok cabang tujuan bertambah).
-- Nomor unik per cabang asal.
CREATE TABLE transfer_stok (
    id BIGSERIAL PRIMARY KEY,
    nomor TEXT NOT NULL,
    dari_cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    ke_cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    status TEXT NOT NULL DEFAULT 'dikirim',
    dikirim_oleh BIGINT NOT NULL REFERENCES pengguna(id),
    dikirim_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    diterima_oleh BIGINT REFERENCES pengguna(id),
    diterima_pada TIMESTAMPTZ,
    catatan TEXT,
    UNIQUE (dari_cabang_id, nomor),
    UNIQUE (id, dari_cabang_id),
    UNIQUE (id, ke_cabang_id),
    CONSTRAINT transfer_cabang_beda CHECK (dari_cabang_id <> ke_cabang_id),
    CONSTRAINT transfer_status_valid CHECK (status IN ('dikirim', 'diterima', 'batal')),
    CONSTRAINT transfer_penerima_sesuai_status CHECK ((status = 'diterima') = (diterima_oleh IS NOT NULL AND diterima_pada IS NOT NULL)),
    CONSTRAINT transfer_nomor_panjang CHECK (char_length(nomor) BETWEEN 1 AND 40),
    CONSTRAINT transfer_catatan_panjang CHECK (char_length(catatan) <= 500)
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

-- Nomor unik per cabang.
CREATE TABLE stok_opname (
    id BIGSERIAL PRIMARY KEY,
    nomor TEXT NOT NULL,
    cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    tanggal DATE NOT NULL,
    dibuat_oleh BIGINT NOT NULL REFERENCES pengguna(id),
    dibuat_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    catatan TEXT,
    UNIQUE (cabang_id, nomor),
    UNIQUE (cabang_id, id),
    CONSTRAINT opname_nomor_panjang CHECK (char_length(nomor) BETWEEN 1 AND 40),
    CONSTRAINT opname_catatan_panjang CHECK (char_length(catatan) <= 500)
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
-- Kasir transaksi harus kasir shift yang sama, dan shift harus di cabang yang sama (FK komposit).
CREATE TABLE transaksi (
    id BIGSERIAL PRIMARY KEY,
    cabang_id BIGINT NOT NULL REFERENCES cabang(id),
    nomor TEXT,
    kode_tahan TEXT,
    shift_id BIGINT NOT NULL,
    kasir_id BIGINT NOT NULL,
    status TEXT NOT NULL DEFAULT 'ditahan',
    subtotal BIGINT NOT NULL DEFAULT 0,
    diskon BIGINT NOT NULL DEFAULT 0,
    total BIGINT NOT NULL DEFAULT 0,
    ukuran_struk TEXT,
    dibuat_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    dibayar_pada TIMESTAMPTZ,
    FOREIGN KEY (cabang_id, shift_id, kasir_id) REFERENCES shift(cabang_id, id, kasir_id),
    UNIQUE (cabang_id, nomor),
    UNIQUE (cabang_id, id),
    CONSTRAINT transaksi_status_valid CHECK (status IN ('ditahan', 'selesai', 'void', 'refund')),
    CONSTRAINT transaksi_nomor_wajib CHECK (status = 'ditahan' OR (nomor IS NOT NULL AND dibayar_pada IS NOT NULL)),
    CONSTRAINT transaksi_total_valid CHECK (subtotal >= 0 AND diskon >= 0 AND diskon <= subtotal AND total = subtotal - diskon),
    CONSTRAINT transaksi_struk_valid CHECK (ukuran_struk IS NULL OR ukuran_struk IN ('58mm', '80mm')),
    CONSTRAINT transaksi_nomor_panjang CHECK (char_length(nomor) BETWEEN 1 AND 40),
    CONSTRAINT transaksi_kode_tahan_panjang CHECK (char_length(kode_tahan) BETWEEN 1 AND 20)
);

CREATE INDEX transaksi_laporan ON transaksi (cabang_id, dibayar_pada) WHERE status <> 'ditahan';
CREATE INDEX transaksi_shift ON transaksi (shift_id);

-- harga_jual dan harga_beli adalah snapshot saat transaksi: HPP = SUM(qty * harga_beli),
-- laba kotor = SUM(qty * harga_jual - diskon) - HPP, sehingga laporan lama tidak berubah saat harga berubah.
-- cabang_id disalin agar produk harus terdaftar di cabang tsb dan promo harus untuk produk yang sama.
CREATE TABLE transaksi_item (
    id BIGSERIAL PRIMARY KEY,
    cabang_id BIGINT NOT NULL,
    transaksi_id BIGINT NOT NULL,
    produk_id BIGINT NOT NULL,
    promo_id BIGINT,
    qty INTEGER NOT NULL,
    harga_jual BIGINT NOT NULL,
    harga_beli BIGINT NOT NULL,
    diskon BIGINT NOT NULL DEFAULT 0,
    FOREIGN KEY (cabang_id, transaksi_id) REFERENCES transaksi(cabang_id, id),
    FOREIGN KEY (cabang_id, produk_id) REFERENCES produk_cabang(cabang_id, produk_id),
    FOREIGN KEY (promo_id, produk_id) REFERENCES promo(id, produk_id),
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
    CONSTRAINT pembayaran_referensi_edc CHECK (metode <> 'edc' OR (no_referensi IS NOT NULL AND no_referensi <> '')),
    CONSTRAINT pembayaran_referensi_panjang CHECK (char_length(no_referensi) <= 100)
);

CREATE INDEX pembayaran_transaksi ON pembayaran (transaksi_id);

-- Kasir hanya mengajukan; keputusan oleh supervisor (Kepala Toko/Owner) dengan PIN atau akun sendiri.
-- Hanya pembatalan penuh: satu permintaan disetujui per transaksi (refund parsial tidak didukung).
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
    CONSTRAINT pembatalan_bukan_diri_sendiri CHECK (diputuskan_oleh IS NULL OR diputuskan_oleh <> diminta_oleh),
    CONSTRAINT pembatalan_alasan_panjang CHECK (char_length(alasan) BETWEEN 1 AND 500),
    CONSTRAINT pembatalan_catatan_panjang CHECK (char_length(catatan_keputusan) <= 500)
);

CREATE UNIQUE INDEX pembatalan_satu_menunggu ON permintaan_pembatalan (transaksi_id) WHERE status = 'menunggu';
CREATE UNIQUE INDEX pembatalan_satu_disetujui ON permintaan_pembatalan (transaksi_id) WHERE status = 'disetujui';

-- ---------------------------------------------------------------- mutasi stok

-- Buku besar stok (append-only): setiap perubahan produk_cabang.stok tercatat di sini.
-- qty bertanda (+ masuk, - keluar); stok_setelah = saldo produk_cabang setelah mutasi.
-- Dokumen sumber dirujuk lewat kolom FK bertipe (bukan polimorfik) sehingga cabang dokumen
-- dijamin sama dengan cabang mutasi: transfer_keluar_id harus transfer dari cabang ini,
-- transfer_masuk_id harus transfer ke cabang ini. stok_masuk dan koreksi tanpa dokumen sumber.
CREATE TABLE mutasi_stok (
    id BIGSERIAL PRIMARY KEY,
    cabang_id BIGINT NOT NULL,
    produk_id BIGINT NOT NULL,
    jenis TEXT NOT NULL,
    qty INTEGER NOT NULL,
    stok_setelah INTEGER NOT NULL,
    transaksi_id BIGINT,
    penerimaan_id BIGINT,
    transfer_keluar_id BIGINT,
    transfer_masuk_id BIGINT,
    opname_id BIGINT,
    catatan TEXT,
    dibuat_oleh BIGINT NOT NULL REFERENCES pengguna(id),
    dibuat_pada TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (cabang_id, produk_id) REFERENCES produk_cabang(cabang_id, produk_id),
    FOREIGN KEY (cabang_id, transaksi_id) REFERENCES transaksi(cabang_id, id),
    FOREIGN KEY (cabang_id, penerimaan_id) REFERENCES penerimaan_barang(cabang_id, id),
    FOREIGN KEY (transfer_keluar_id, cabang_id) REFERENCES transfer_stok(id, dari_cabang_id),
    FOREIGN KEY (transfer_masuk_id, cabang_id) REFERENCES transfer_stok(id, ke_cabang_id),
    FOREIGN KEY (cabang_id, opname_id) REFERENCES stok_opname(cabang_id, id),
    CONSTRAINT mutasi_jenis_valid CHECK (jenis IN ('stok_masuk', 'penerimaan_po', 'transfer_keluar', 'transfer_masuk', 'opname', 'penjualan', 'pembatalan_penjualan', 'koreksi')),
    CONSTRAINT mutasi_qty_valid CHECK (qty <> 0 AND stok_setelah >= 0),
    CONSTRAINT mutasi_arah_valid CHECK ((jenis IN ('penjualan', 'transfer_keluar') AND qty < 0) OR (jenis IN ('stok_masuk', 'penerimaan_po', 'transfer_masuk', 'pembatalan_penjualan') AND qty > 0) OR jenis IN ('opname', 'koreksi')),
    CONSTRAINT mutasi_referensi_sesuai_jenis CHECK ((jenis IN ('penjualan', 'pembatalan_penjualan')) = (transaksi_id IS NOT NULL) AND (jenis = 'penerimaan_po') = (penerimaan_id IS NOT NULL) AND (jenis = 'transfer_keluar') = (transfer_keluar_id IS NOT NULL) AND (jenis = 'transfer_masuk') = (transfer_masuk_id IS NOT NULL) AND (jenis = 'opname') = (opname_id IS NOT NULL)),
    CONSTRAINT mutasi_catatan_panjang CHECK (char_length(catatan) <= 500)
);

CREATE INDEX mutasi_stok_riwayat ON mutasi_stok (cabang_id, produk_id, dibuat_pada);
-- Mencegah dokumen sumber yang sama memposting mutasi ganda untuk produk yang sama.
CREATE UNIQUE INDEX mutasi_stok_unik_transaksi ON mutasi_stok (jenis, transaksi_id, produk_id) WHERE transaksi_id IS NOT NULL;
CREATE UNIQUE INDEX mutasi_stok_unik_penerimaan ON mutasi_stok (penerimaan_id, produk_id) WHERE penerimaan_id IS NOT NULL;
CREATE UNIQUE INDEX mutasi_stok_unik_transfer_keluar ON mutasi_stok (transfer_keluar_id, produk_id) WHERE transfer_keluar_id IS NOT NULL;
CREATE UNIQUE INDEX mutasi_stok_unik_transfer_masuk ON mutasi_stok (transfer_masuk_id, produk_id) WHERE transfer_masuk_id IS NOT NULL;
CREATE UNIQUE INDEX mutasi_stok_unik_opname ON mutasi_stok (opname_id, produk_id) WHERE opname_id IS NOT NULL;

-- Append-only: tolak UPDATE, DELETE, dan TRUNCATE. Koreksi dicatat sebagai mutasi baru.
CREATE FUNCTION mutasi_stok_tolak_ubah() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'mutasi_stok bersifat append-only (% ditolak)', TG_OP;
    RETURN NULL;
END;
$$;

CREATE TRIGGER mutasi_stok_append_only_baris BEFORE UPDATE OR DELETE ON mutasi_stok FOR EACH ROW EXECUTE FUNCTION mutasi_stok_tolak_ubah();
CREATE TRIGGER mutasi_stok_append_only_truncate BEFORE TRUNCATE ON mutasi_stok FOR EACH STATEMENT EXECUTE FUNCTION mutasi_stok_tolak_ubah();
