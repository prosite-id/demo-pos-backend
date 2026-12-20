// Package auth berisi autentikasi (kata sandi, token sesi, PIN supervisor) dan hak akses
// tiga peran POS Modern: Kasir, Kepala Toko, dan Owner.
//
// # Aturan untuk endpoint baru
//
//   - Bungkus setiap endpoint bisnis dengan Layanan.Wajib(izin, ...) atau, bila datanya per cabang
//     dan ID cabang ada di path, Layanan.WajibCabang(izin, CabangPath("id"), ...).
//   - Wajib/WajibCabang tidak melihat body atau query. Endpoint yang menerima cabang_id (atau
//     dokumen milik cabang) dari body/query/database HARUS memanggil PenggunaDari(ctx).BolehCabang(id)
//     sendiri sebelum membaca/menulis data, dan menolak dengan 403 bila false.
//   - Approval void/refund memakai Layanan.VerifikasiSupervisor.
//
// # Risiko yang diterima (fase 1)
//
//   - Pembatas percobaan gagal (per akun, per pasangan peminta+supervisor, per akun supervisor,
//     per IP) hanya di memori proses: hilang saat restart dan tidak dibagi antar instance. Jumlah
//     entrinya dibatasi keras; bila penuh oleh kunci yang sedang terkunci, kunci baru tidak dicatat.
//     Menyerang itu butuh puluhan ribu kunci terkunci sekaligus (penyerang terdistribusi).
//   - Penguncian login per nama akun: pihak yang tahu nama pengguna bisa mengunci akun itu 15 menit
//     dengan 5 percobaan gagal. Dipilih agar tebakan sandi tetap terbatas walau IP berganti-ganti.
//   - Penguncian per IP memakai alamat koneksi; di belakang reverse proxy atur
//     TRUST_X_FORWARDED_FOR=true (satu proxy tepercaya). Hitungan IP tidak direset saat login
//     sukses agar satu akun sah tidak menghapus jejak tebakan dari IP yang sama.
//   - Token sesi (TTL 12 jam) tidak bisa dicabut satu per satu dan tidak batal saat kata sandi
//     diganti, karena skema belum punya kolom waktu ganti sandi/versi token. Penonaktifan akun dan
//     perubahan peran langsung berlaku karena pengguna dibaca ulang dari Store tiap request.
//     Pencabutan token butuh migrasi dan menjadi task lanjutan.
package auth
