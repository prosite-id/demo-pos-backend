# Deployment

Backend dikemas sebagai satu image Docker (`Dockerfile`) dan dijalankan dengan `docker-compose.yml`.
Staging dan produksi memakai image dan compose yang sama; bedanya hanya berkas env di server.

## Environment

| | development | staging | production |
|---|---|---|---|
| `APP_ENV` | kosong / `development` | `staging` | `production` |
| Database | bebas | PostgreSQL terpisah | PostgreSQL terpisah |
| TLS database | bebas | wajib (kecuali `DATABASE_TLS_OPSIONAL=true`) | wajib (kecuali `DATABASE_TLS_OPSIONAL=true`) |
| `AUTH_SECRET` | acak | **berbeda** dari produksi | **berbeda** dari staging |

TLS database diperiksa saat start: `DATABASE_URL` (bentuk URL maupun `key=value`, juga `PGSSLMODE`) harus memakai
`sslmode=require`, `verify-ca`, atau `verify-full`. `disable`, `allow`, `prefer`, sslmode kosong (bawaan `prefer`),
dan DSN yang tidak bisa di-parse ditolak. Pengecualian hanya lewat `DATABASE_TLS_OPSIONAL=true`.

Daftar variabel ada di `.env.example`. Berkas env berisi rahasia dan hanya disimpan di server
(mis. `/etc/pos/staging.env`, `/etc/pos/production.env`, izin `600`), tidak pernah di repo.
Staging dan produksi tidak boleh berbagi database maupun `AUTH_SECRET`.

## Deploy

```sh
ENV_FILE=/etc/pos/staging.env IMAGE_TAG=<tag> docker compose up -d --build
```

Urutannya: image dibangun, layanan `migrasi` menjalankan `app migrate` (menerapkan berkas `*.up.sql`
yang belum tercatat di tabel `schema_migrations`, dengan kunci advisory agar aman bila dijalankan bersamaan),
lalu `app` dijalankan hanya bila migrasi sukses. Server berhenti dengan anggun pada SIGTERM
(batas 20 detik) sehingga request yang sedang berjalan sempat selesai.

Port dibuka hanya di `127.0.0.1:${HOST_PORT:-8080}`. Pasang reverse proxy TLS (mis. nginx/Caddy) di depannya;
isi `TRUST_X_FORWARDED_FOR=true` hanya bila ada tepat satu proxy tepercaya.

Cek kesehatan: `GET /health` mengembalikan `200 ok`.

## Migrasi manual

```sh
ENV_FILE=/etc/pos/staging.env docker compose run --rm migrasi
```

`app migrate` hanya membutuhkan `APP_ENV` dan `DATABASE_URL`; `AUTH_SECRET` tidak diperlukan.

Migrasi hanya maju (up). Rollback memakai berkas `*.down.sql` secara manual dan hanya setelah backup database.
Setelah menjalankan `*.down.sql`, hapus juga baris versinya, kalau tidak `app migrate` berikutnya menganggap
versi itu sudah terpasang dan tidak menerapkannya ulang:

```sql
DELETE FROM schema_migrations WHERE versi = '0001_skema_multi_cabang';
```

## Database yang skemanya sudah dipasang manual

Bila skema sudah dipasang lewat `psql` (tanpa tabel `schema_migrations`), `app migrate` akan gagal dengan
"already exists". Pilih salah satu:

- Pakai database baru yang kosong (disarankan untuk staging), atau
- Tandai versi yang sudah terpasang sebagai selesai, lalu jalankan `app migrate`:

```sql
CREATE TABLE IF NOT EXISTS schema_migrations (
    versi TEXT PRIMARY KEY,
    diterapkan_pada TIMESTAMPTZ NOT NULL DEFAULT now());
INSERT INTO schema_migrations(versi) VALUES ('0001_skema_multi_cabang') ON CONFLICT DO NOTHING;
```

Tandai hanya versi yang benar-benar sudah terpasang penuh; versi yang belum akan diterapkan oleh `app migrate`.

## Backup database otomatis

Layanan `backup` di `docker-compose.yml` menjalankan `app backup-berkala`: `pg_dump` (format custom) setiap
`BACKUP_INTERVAL` (bawaan 24 jam) ke direktori `BACKUP_DIR`, lalu menghapus backup yang lebih tua dari
`BACKUP_RETENSI_HARI` (bawaan 14 hari; backup terbaru selalu disimpan). Layanan ini start setelah migrasi sukses
dan ikut `docker compose up -d`. Backup pertama dibuat saat start bila belum ada backup dalam satu interval,
jadi deploy ulang tidak membuat backup ganda.

Persiapan di server (sekali saja), karena container berjalan sebagai uid 10001:

```sh
sudo install -d -o 10001 -g 10001 -m 700 /var/backups/pos   # atau isi BACKUP_HOST_DIR di env compose
```

- Nama berkas `pos-YYYYMMDDTHHMMSSZ.dump` (UTC), izin `0600`. Ditulis ke `.dump.tmp` dulu lalu di-rename, jadi
  berkas `.dump` selalu utuh. Isinya data pelanggan dan hash kata sandi: perlakukan sebagai rahasia.
- Kredensial dikirim ke `pg_dump` lewat environment (`PGPASSWORD`, `PGSSLMODE`, dst.), bukan argumen, dan memakai
  `DATABASE_URL` yang sama dengan aplikasi (TLS di staging/produksi ikut berlaku). Pakai akun database dengan
  hak baca saja bila memungkinkan.
- Hanya `PATH`, `HOME`, `LANG`/`LC_*`, `TMPDIR`, `TZ`, dan variabel libpq `PG*` (ditambah hasil terjemahan
  `DATABASE_URL`) yang diteruskan ke `pg_dump`; `AUTH_SECRET` dan variabel lain tidak ikut. Parameter
  `DATABASE_URL` yang khusus pgx (mis. `pool_max_conns`, `statement_cache_capacity`, `search_path`) tidak
  dipahami libpq: diabaikan dan namanya dicatat di log saat start. `DATABASE_URL` yang tidak bisa
  diterjemahkan membuat layanan gagal saat start, bukan saat backup pertama.
- Batas waktu satu dump `BACKUP_TIMEOUT` (bawaan 30 menit). Bila log menunjukkan `signal: killed` atau
  `deadline exceeded`, naikkan nilainya (mis. `2h`).
- Ukuran: retensi hanya berdasarkan umur, tanpa batas ukuran. Satu berkas lebih kecil dari database karena
  format custom terkompresi, tetapi rasionya bergantung isi data: ukur dari berkas backup pertama
  (bandingkan dengan `SELECT pg_size_pretty(pg_database_size(current_database()))`). Kebutuhan disk kira-kira
  ukuran satu berkas x (`BACKUP_RETENSI_HARI` x 24 jam / `BACKUP_INTERVAL`) + satu berkas untuk dump yang
  sedang berjalan. Pastikan volume `BACKUP_HOST_DIR` punya ruang lebih dan pantau pemakaiannya (`df`), karena
  disk penuh membuat backup gagal.
- Versi `pg_dump` di image (`postgresql16-client`) harus >= versi server PostgreSQL; naikkan paketnya di
  `Dockerfile` bila server lebih baru.
- Kegagalan dicatat di log layanan (`docker compose logs backup`, cari `backup: GAGAL`) dan dicoba lagi tiap
  15 menit. Pantau log tersebut atau umur berkas terbaru di direktori backup.
- Backup sekali jalan (mis. sebelum rollback migrasi): `ENV_FILE=... docker compose run --rm backup backup`.

Pemulihan (ke database kosong, mis. staging, untuk menguji backup secara berkala):

```sh
pg_restore --no-owner --no-acl --exit-on-error --dbname="$DATABASE_URL" /var/backups/pos/pos-<waktu>.dump
```

Gunakan `--clean --if-exists` hanya bila sengaja menimpa database yang berisi data. Hentikan layanan `app`
selama pemulihan ke database produksi.

Backup di sini hanya salinan di host yang sama. Salinan di luar server (object storage, snapshot disk, atau
rsync ke mesin lain) dan enkripsinya diatur di infrastruktur; tanpa itu backup tidak melindungi dari kehilangan
server/disk.

## Di luar lingkup repo ini

Penyediaan server/VM, DNS, sertifikat TLS, reverse proxy, penyimpanan backup di luar server, dan pipeline CI/CD
yang memicu deploy diatur di infrastruktur, bukan di repositori ini.
