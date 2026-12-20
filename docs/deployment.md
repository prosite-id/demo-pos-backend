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

## Di luar lingkup repo ini

Penyediaan server/VM, DNS, sertifikat TLS, reverse proxy, backup database, dan pipeline CI/CD yang memicu
deploy diatur di infrastruktur, bukan di repositori ini.
