# Kajian teknis: mode offline kasir (T-275)

Kajian ini menjawab: bagaimana kasir tetap bisa menjual saat internet toko putus, dan apa yang harus
disiapkan backend. Ruang lingkupnya backend (API, data, migrasi). Sisi klien (service worker,
penyimpanan lokal, UI, pencetakan) dikerjakan task frontend dan hanya disebut sebagai kebutuhan.
Tidak ada kode yang diubah oleh task ini.

## Ringkasan dan rekomendasi

1. Fase 1 adalah web responsif tanpa aplikasi native. Mode offline yang realistis adalah **jual-saja
   (store-and-forward)**. Selama offline kasir hanya bisa mencari produk dari katalog yang sudah
   tersimpan, menjual, dan mencetak struk. Transaksi masuk antrean di perangkat lalu dikirim ke server
   saat koneksi pulih. Fitur lain tetap wajib online: buka/tutup shift, void/refund (butuh approval
   supervisor), stok masuk, opname, transfer, PO, dan laporan.
2. Server tetap sumber kebenaran. Offline tidak boleh melonggarkan aturan akses: Kasir tetap tidak bisa
   mengirim harga, dan harga beli (HPP) tidak pernah dikirim ke perangkat.
3. Urutan pengerjaan backend:
   - **Tahap A (sebaiknya masuk fase 1, murah dan berguna walau tanpa offline):** idempotensi penjualan
     dan endpoint katalog delta.
   - **Tahap B (offline penuh untuk jual):** endpoint sinkron batch, riwayat harga, kebijakan konflik,
     dan penanda tinjau.
   - Tahap B sebaiknya menunggu jawaban klien soal kualitas internet toko utama (lihat "Pertanyaan
     untuk klien"). Bila internet toko stabil dan ada koneksi cadangan (hotspot 4G), tahap A saja sudah
     cukup untuk go-live 1–2 bulan.
4. Opsi yang tidak dipilih: server lokal di toko (menambah beban operasional dan replikasi dua arah,
   tidak sepadan untuk satu toko) dan aplikasi native (di luar fase 1).

## Kondisi kode saat ini

Dibaca dari `penjualan/`, `migrasi/0001_skema_multi_cabang.up.sql`, dan `auth/`.

| Temuan | Dampak pada offline |
|---|---|
| `POST /api/cabang/{id}/transaksi` tidak idempoten. Kirim ulang (timeout, klik ganda, antrean ulang) membuat transaksi kedua dan mengurangi stok dua kali. | Antrean offline pasti mengirim ulang. Ini syarat wajib. |
| `Store.Jual` memakai harga server saat itu (`COALESCE(pc.harga_jual, p.harga_jual)`) dan menolak `ErrBayarKurang` bila pembayaran kurang dari total server. | Harga bisa berubah antara struk offline dan sinkron. Pelanggan sudah membayar. |
| `SusunItem` menolak produk nonaktif dan stok kurang. `produk_cabang.stok >= 0` dan `mutasi_stok.stok_setelah >= 0` adalah CHECK. | Barang sudah dibawa pulang, jadi penjualan offline tidak boleh dibuang karena stok sistem kurang. |
| Nomor `TRX-{kode}-{YYMMDD}-{urut}` dibuat server lewat `urutan_dokumen`, periode dari `Waktu` (WIB). `Waktu` diisi `h.now()`. | Struk offline butuh nomor sebelum server menjawab. Waktu harus berasal dari waktu kejadian, bukan waktu sinkron. |
| Penjualan harus punya shift terbuka milik kasir (`FOR SHARE`). Hanya satu shift terbuka per kasir dan per terminal. | Sinkron yang terlambat bisa bertemu shift yang sudah ditutup. Endpoint buka/tutup shift belum ada di repo. |
| Body dibatasi 32 KB (`maksBody`), maks 100 item per transaksi. | Batch sinkron butuh batas sendiri. |
| Token berlaku 12 jam (`TTLToken`, satu shift). `kasir_id` diambil dari token. | Token bisa habis saat offline. Sinkron memakai identitas yang sedang login, jadi transaksi kasir A bisa tercatat atas nama B. Harus dicegah. |
| `GET /api/cabang/{id}/produk` menyembunyikan `harga_beli` bagi peran tanpa `IzinProdukKelola`. | Cocok untuk katalog offline, tetapi belum ada versi/delta. |
| Belum ada riwayat harga. Hanya `produk.diubah_pada`. | Sinkron tidak bisa memeriksa harga yang dilihat kasir saat offline. |
| Tidak ada integrasi payment gateway. QRIS/kartu via EDC dicatat manual (nominal + nomor referensi). | Tidak ada pembayaran yang secara teknis mustahil offline. Risikonya ada di pencatatan manual (referensi ganda). |

## Desain yang diusulkan

### 1. Idempotensi (Tahap A)

- Klien membuat `id_klien` (UUID v4) saat kasir menekan Bayar, dan mengirimnya pada setiap percobaan.
  Lewat body (`id_klien`) atau header `Idempotency-Key`; pilih satu, body lebih mudah diuji.
- Kolom baru `transaksi.id_klien UUID` dengan indeks unik parsial `(cabang_id, id_klien) WHERE id_klien IS NOT NULL`.
- Kirim ulang dengan `id_klien` yang sama dan isi yang sama mengembalikan transaksi yang sudah ada
  (status 200, bukan 201). Isi berbeda mengembalikan 409. Simpan `hash_permintaan` untuk
  membandingkan.
- Dua permintaan serentak: yang kedua kena pelanggaran unique, lalu membaca baris pemenang. Jangan
  mengandalkan SELECT-lalu-INSERT.
- Berlaku juga untuk jalur online, jadi menutup risiko transaksi ganda saat jaringan lambat.

### 2. Katalog untuk perangkat (Tahap A)

- `GET /api/cabang/{id}/katalog?sejak=<versi>` mengembalikan produk yang berubah setelah `versi`,
  termasuk yang dinonaktifkan (penanda hapus), harga efektif cabang, dan `versi` baru. Versi dari
  `produk.diubah_pada`; perlu juga mengikutkan perubahan `produk_cabang.harga_jual`, yang saat ini
  tidak punya penanda waktu.
- Tidak memuat `harga_beli`. Stok boleh ikut sebagai informasi, tetapi ditandai perkiraan dan tidak
  dipakai untuk menolak penjualan offline.
- Katalog di perangkat adalah data jual yang boleh dilihat Kasir. Tidak menyimpan data peran lain.

### 3. Nomor dan waktu (Tahap B)

- Klien membuat `nomor_lokal` untuk struk: `OFF-{terminal}-{YYMMDD}-{urut lokal}`. Struk diberi
  tulisan "belum tersinkron". Server menyimpan `nomor_lokal` (unik per cabang) dan memberi nomor `TRX-`
  resmi saat sinkron. Pemetaan keduanya dikembalikan ke klien dan dapat dicari oleh Kepala Toko.
- Klien mengirim `waktu_klien`. Server menyimpannya sebagai `dibayar_pada`, supaya laporan harian
  (yang membaca `dibayar_pada`) jatuh ke hari yang benar. Waktu sinkron disimpan terpisah
  (`disinkron_pada`). Periode nomor `TRX-` memakai `waktu_klien`, jadi nomor bisa tidak berurutan
  menurut waktu sinkron. Ini diterima.
- Validasi `waktu_klien`: tidak lebih awal dari `shift.dibuka_pada`, tidak lebih dari toleransi
  (usul 5 menit) di depan waktu server, dan tidak lebih tua dari batas offline (usul 72 jam). Di luar
  itu ditolak ke karantina (lihat bagian 6).

### 4. Harga (Tahap B)

Kasir tidak boleh mengirim harga, dan aturan itu tidak berubah. Masalahnya harga yang dicetak di struk
offline adalah harga katalog lokal, yang bisa lebih lama dari server.

- Tambah tabel `riwayat_harga (produk_id, cabang_id NULL, harga_jual, berlaku_dari)` yang diisi setiap
  harga berubah (master maupun harga cabang), dan satu-satunya sumber harga untuk sinkron.
- Saat sinkron, server menghitung harga yang berlaku pada `waktu_klien` dari riwayat itu, bukan harga
  sekarang. Klien mengirim `versi_katalog` yang dipakainya hanya untuk diagnosis.
- Bila total server berbeda dari `total_struk` yang dikirim klien, transaksi tetap dicatat dengan harga
  server, diberi `perlu_tinjau = true` dan selisihnya disimpan. Selisih ini harus tampak bagi Kepala
  Toko (kas shift bisa tidak cocok). Uang yang sudah diterima tidak boleh membuat transaksi ditolak.
- Karena itu pemeriksaan `ErrBayarKurang` di jalur sinkron dibandingkan terhadap `total_struk`
  yang dibayar pelanggan, bukan total server. Di jalur online pemeriksaan tidak berubah.

### 5. Stok (Tahap B)

Penjualan online tetap ditolak bila stok kurang. Di jalur sinkron penjualan diterima bila produk ada
di cabang itu, termasuk produk yang kemudian dinonaktifkan.

- Bila stok sistem kurang dari qty terjual, jangan melonggarkan CHECK `stok >= 0`. Catat dulu
  mutasi `koreksi` positif sebesar selisih (catatan: "koreksi akibat penjualan offline <id_klien>"),
  lalu mutasi `penjualan`. Rantai `stok_setelah` tetap konsisten, saldo berakhir di 0, dan transaksi
  diberi `perlu_tinjau`. Kepala Toko menyelesaikannya lewat stok opname.
- `koreksi` positif tidak boleh bisa dipicu Kasir secara bebas. Hanya jalur sinkron yang membuatnya,
  dan jumlahnya dibatasi qty transaksi itu sendiri.

### 6. Hasil sinkron dan karantina (Tahap B)

`POST /api/cabang/{id}/transaksi/sinkron`, izin `IzinTransaksiJual`, cabang sendiri.

- Isi: daftar transaksi (maks 50), tiap transaksi berisi `id_klien`, `nomor_lokal`, `waktu_klien`,
  item, pembayaran, `ukuran_struk`, `total_struk`. Batas body dinaikkan khusus endpoint ini
  (usul 512 KB). Batas 32 KB untuk endpoint biasa tidak diubah.
- Diproses berurutan menurut `waktu_klien`, tiap transaksi dalam DB transaction sendiri. Satu yang gagal
  tidak menggagalkan yang lain. Respons per transaksi: `dibuat`, `duplikat` (idempoten), `perlu_tinjau`,
  atau `ditolak` beserta alasan.
- Yang ditolak (produk tidak dikenal di cabang, `waktu_klien` di luar batas, kasir tidak cocok) disimpan
  utuh di tabel `sinkron_ditolak (cabang_id, kasir_id, id_klien, payload JSONB, alasan, dibuat_pada)`
  agar data uang tidak hilang diam-diam dan bisa ditinjau manusia. Klien tidak menghapus antrean untuk
  yang `ditolak` sampai ada pengakuan.
- Shift: transaksi dilekatkan ke shift kasir yang mencakup `waktu_klien`, bukan shift yang sedang
  terbuka. Bila shift itu sudah ditutup, transaksi tetap diterima, ditandai `sinkron_terlambat`, dan
  laporan kas shift harus dihitung ulang. Klien sebaiknya memblokir tutup shift selama antrean tidak
  kosong; server tidak bisa memastikannya sendiri.
- Identitas: setiap catatan antrean membawa `kasir_id` saat dibuat. Server menolak bila tidak sama dengan
  pengguna pada token sinkron. Hasilnya, token kasir yang sudah habis berarti kasir itu login lagi
  untuk sinkron, tidak bisa dilakukan akun lain.
- Referensi pembayaran ganda: nomor referensi non-tunai yang sudah ada untuk cabang dan metode yang sama
  diberi `perlu_tinjau`, tidak ditolak.

### 7. Skema (migrasi 0002, aditif)

Kolom baru di `transaksi`: `id_klien UUID`, `hash_permintaan TEXT`, `nomor_lokal TEXT`,
`sumber TEXT CHECK (sumber IN ('online','offline')) DEFAULT 'online'`, `waktu_klien TIMESTAMPTZ`,
`disinkron_pada TIMESTAMPTZ`, `perlu_tinjau BOOLEAN DEFAULT FALSE`, `catatan_tinjau TEXT`. Tabel baru:
`riwayat_harga` dan `sinkron_ditolak`. Semuanya nullable atau berbawaan, jadi aman diterapkan di
database yang sudah berisi data lewat `app migrate`. Sediakan `0002_*.down.sql`. Isi awal
`riwayat_harga` dari harga yang berlaku sekarang.

### 8. Yang tetap online-saja dan alasannya

| Fitur | Alasan |
|---|---|
| Buka/tutup shift | Kas awal/akhir dan satu-shift-per-kasir harus dijaga server. |
| Void/refund | Perlu PIN atau akun supervisor yang diverifikasi server. |
| Hold transaksi | Cukup disimpan lokal di perangkat, tidak disinkronkan. Endpoint hold belum ada. |
| Stok masuk, opname, transfer, PO | Mengubah saldo stok bersama; konflik antar pengguna tidak aman diantrekan. |
| Laporan dan dashboard | Data diagregasi di server. |

### 9. Keamanan dan penyalahgunaan

- Perangkat menyimpan transaksi dan katalog. Tanpa `harga_beli`, tanpa data pelanggan, tanpa kredensial
  (PIN supervisor tidak pernah disimpan atau di-cache).
- Antrean offline bisa dipalsukan oleh klien yang dimodifikasi. Mitigasi: harga selalu dihitung server
  dari riwayat harga, `waktu_klien` dibatasi jendela, `kasir_id` dicocokkan dengan token, semua baris
  diberi `sumber = 'offline'`, dan owner bisa melihat porsi transaksi offline per terminal serta daftar
  `perlu_tinjau`.
- Tidak ada rahasia baru. Batas offline (72 jam), toleransi jam (5 menit), dan batas batch adalah
  konstanta kode; bila ingin diatur per lingkungan, tambahkan sebagai variabel env bernama jelas
  di `.env.example` (tanpa nilai rahasia).

## Estimasi backend

| Pekerjaan | Jam |
|---|---|
| Tahap A: idempotensi (migrasi, store, handler, test serentak) | 8 |
| Tahap A: katalog delta (versi harga cabang, handler, test) | 6 |
| Tahap B: riwayat harga + pengisian awal + hook saat harga berubah | 6 |
| Tahap B: endpoint sinkron, shift terlambat, koreksi stok, karantina | 16 |
| Tahap B: test integrasi Postgres (serentak, duplikat, stok kurang, harga berubah, shift tutup) | 8 |
| Dokumentasi API dan runbook tinjau | 2 |
| **Total** | **≈ 46** (A ≈ 14, B ≈ 32) |

Estimasi 8 jam task ini hanya untuk kajian. Angka di atas bukan komitmen dan perlu dipecah menjadi task
sendiri setelah klien menjawab.

## Pekerjaan frontend yang dibutuhkan (di luar repo ini)

Service worker untuk shell aplikasi, penyimpanan lokal (IndexedDB) untuk katalog dan antrean, indikator
status sambungan dan jumlah antrean, pembuatan `id_klien` dan `nomor_lokal`, pencetakan struk tanpa
layanan cloud (printer thermal harus terjangkau tanpa internet), blokir tutup shift saat antrean tidak
kosong, dan layar tinjau untuk transaksi `ditolak`/`perlu_tinjau`.

## Pertanyaan untuk klien

1. Seberapa sering internet toko utama putus dan berapa lama biasanya? Ini menentukan apakah Tahap B
   masuk fase 1.
2. Berapa terminal kasir per toko, dan berapa transaksi per hari?
3. Bila stok sistem 0 tetapi barang fisik ada, apakah tetap boleh dijual (selama offline)?
4. Bila harga berubah saat toko offline, harga struk yang dipegang pelanggan atau harga baru yang berlaku?
   Rekomendasi kajian ini: harga yang berlaku pada waktu kejadian, selisih ditinjau.
5. Siapa yang meninjau transaksi `perlu_tinjau` (Kepala Toko per cabang, Owner)?
6. Printer thermal terhubung dengan cara apa (USB, Bluetooth, jaringan lokal)? Ini menentukan apakah
   cetak struk bisa jalan saat internet putus.
7. Apakah ada koneksi cadangan (hotspot 4G) yang cukup, sehingga offline cukup ditunda?

## Risiko

| Risiko | Mitigasi |
|---|---|
| Transaksi ganda | Tahap A (idempotensi) sebelum apa pun. |
| Kas shift tidak cocok karena harga/stok berubah | `perlu_tinjau`, selisih tercatat, laporan terpisah. |
| Jam perangkat salah | Jendela `waktu_klien`, karantina bila di luar batas. |
| Perangkat hilang atau rusak sebelum sinkron | Transaksi di antrean hilang. Tampilkan jumlah antrean, dorong sinkron berkala, dan sebut risiko ini ke klien. |
| Kehabisan kuota penyimpanan browser | Estimasi ±1–2 KB per transaksi, jadi ratusan transaksi per hari tidak masalah. Klien tetap harus menolak menjual bila penyimpanan gagal. |
| Kompleksitas melebihi jadwal 1–2 bulan | Pisahkan Tahap A dan B seperti di atas. |
