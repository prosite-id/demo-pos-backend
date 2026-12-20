package auth

import (
	"net/http"
	"testing"
	"time"
)

func TestIPDariXForwardedFor(t *testing.T) {
	kasus := []struct{ remote, xff, want string }{
		{"10.0.0.1:1234", "", "10.0.0.1"},
		{"10.0.0.1:1234", "198.51.100.7", "198.51.100.7"},
		{"10.0.0.1:1234", "6.6.6.6, 198.51.100.7", "198.51.100.7"}, // entri awal bisa dipalsukan klien
		{"10.0.0.1:1234", "198.51.100.7, bukan-ip", "10.0.0.1"},
		{"10.0.0.1:1234", "bukan-ip", "10.0.0.1"},
	}
	for _, c := range kasus {
		r, _ := http.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if got := IPDariXForwardedFor(r); got != c.want {
			t.Errorf("remote=%s xff=%q: got %s, want %s", c.remote, c.xff, got, c.want)
		}
	}
}

func TestPembatasPenuhMembuangHitunganTerkecil(t *testing.T) {
	waktu := time.Date(2026, 1, 5, 8, 0, 0, 0, time.UTC)
	b := newPembatas(10, 15*time.Minute, func() time.Time { return waktu })
	b.kapasitas = 3
	b.catatGagal("korban")
	b.catatGagal("korban")
	b.catatGagal("korban") // gagal = 3
	b.catatGagal("a")      // gagal = 1
	b.catatGagal("b")      // gagal = 1
	b.catatGagal("c")      // penuh: salah satu dari a/b dibuang, korban tetap
	if e, ok := b.entri["korban"]; !ok || e.gagal != 3 {
		t.Errorf("hitungan korban tidak boleh terbuang: %+v", e)
	}
	if len(b.entri) != 3 {
		t.Errorf("entri = %d, want 3", len(b.entri))
	}
}
