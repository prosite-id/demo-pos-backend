package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"app/auth"
	"app/laporan"
	"app/pembatalan"
	"app/pembelian"
	"app/penjualan"
	"app/produk"
)

func TestCompatHandlerRoutes(t *testing.T) {
	penanda, err := auth.NewPenanda(strings.Repeat("r", auth.MinPanjangRahasia))
	if err != nil {
		t.Fatal(err)
	}
	l, err := auth.NewLayanan(storeKosong{}, penanda, auth.Opsi{Iterasi: 10})
	if err != nil {
		t.Fatal(err)
	}
	h := newCompatHandler(nil, l, newMux(l, produk.StoreSQL{}, penjualan.StoreSQL{}, pembatalan.StoreSQL{}, pembelian.StoreSQL{}, laporan.StoreSQL{}))
	for _, tc := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/api/auth/login", `{"username":"tidak.ada","password":"x"}`, 401},
		{"POST", "/api/auth/login", `{}`, 400},
		{"GET", "/api/cabang", "", 401},
		{"GET", "/api/pengguna", "", 401},
		{"GET", "/api/shift/aktif", "", 401},
		{"POST", "/api/transaksi/bayar", `{}`, 401},
		{"GET", "/api/stok", "", 401},
		{"GET", "/api/void-refund?status=menunggu", "", 401},
		{"GET", "/api/po", "", 401},
		{"GET", "/api/promo", "", 401},
		{"GET", "/api/dashboard", "", 401},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if rec.Code != tc.want {
			t.Fatalf("%s %s: expected %d, got %d (%s)", tc.method, tc.path, tc.want, rec.Code, rec.Body.String())
		}
	}
	if got := mapMutasiJenis("stok_masuk"); got != "masuk" {
		t.Fatalf("expected masuk, got %s", got)
	}
	if got := mapMutasiJenis("pembatalan_penjualan"); got != "void_refund" {
		t.Fatalf("expected void_refund, got %s", got)
	}
}
