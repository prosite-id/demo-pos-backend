// Package migrasi menyimpan migrasi skema PostgreSQL yang di-embed ke biner.
package migrasi

import "embed"

// FS berisi berkas *.up.sql dan *.down.sql, diurutkan berdasarkan nama.
//
//go:embed *.sql
var FS embed.FS
