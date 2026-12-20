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

Migrasi hanya maju (up). Rollback memakai berkas `*.down.sql` secara manual dan hanya setelah backup database.

## Di luar lingkup repo ini

Penyediaan server/VM, DNS, sertifikat TLS, reverse proxy, backup database, dan pipeline CI/CD yang memicu
deploy diatur di infrastruktur, bukan di repositori ini.
