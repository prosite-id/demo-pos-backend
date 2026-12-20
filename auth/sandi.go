package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
)

const (
	skemaHash        = "pbkdf2-sha256"
	iterasiBawaan    = 600_000 // rekomendasi OWASP untuk PBKDF2-HMAC-SHA256
	iterasiMaksimum  = 5_000_000
	panjangGaram     = 16
	panjangKunciHash = 32
)

// Pengacak men-hash dan memverifikasi kata sandi/PIN. Format tersimpan (muat di kolom
// kata_sandi_hash/pin_hash, maks 255 karakter): pbkdf2-sha256$iterasi$garam$hash (base64 tanpa padding).
type Pengacak struct {
	Iterasi int // 0 = iterasiBawaan
}

func (p Pengacak) iterasi() int {
	if p.Iterasi <= 0 {
		return iterasiBawaan
	}
	return p.Iterasi
}

// Hash menghasilkan hash baru dengan garam acak.
func (p Pengacak) Hash(rahasia string) (string, error) {
	garam := make([]byte, panjangGaram)
	if _, err := rand.Read(garam); err != nil {
		return "", fmt.Errorf("membuat garam: %w", err)
	}
	n := p.iterasi()
	kunci := pbkdf2SHA256([]byte(rahasia), garam, n, panjangKunciHash)
	enc := base64.RawStdEncoding
	return fmt.Sprintf("%s$%d$%s$%s", skemaHash, n, enc.EncodeToString(garam), enc.EncodeToString(kunci)), nil
}

// Cocok membandingkan rahasia dengan hash tersimpan dalam waktu konstan.
func Cocok(hash, rahasia string) bool {
	bagian := strings.Split(hash, "$")
	if len(bagian) != 4 || bagian[0] != skemaHash {
		return false
	}
	n, err := strconv.Atoi(bagian[1])
	if err != nil || n <= 0 || n > iterasiMaksimum {
		return false
	}
	enc := base64.RawStdEncoding
	garam, err := enc.DecodeString(bagian[2])
	if err != nil || len(garam) == 0 {
		return false
	}
	harapan, err := enc.DecodeString(bagian[3])
	if err != nil || len(harapan) == 0 {
		return false
	}
	kunci := pbkdf2SHA256([]byte(rahasia), garam, n, len(harapan))
	return subtle.ConstantTimeCompare(kunci, harapan) == 1
}

// pbkdf2SHA256 mengimplementasikan PBKDF2 (RFC 8018) dengan HMAC-SHA256 memakai stdlib saja.
func pbkdf2SHA256(sandi, garam []byte, iterasi, panjang int) []byte {
	prf := hmac.New(sha256.New, sandi)
	hLen := prf.Size()
	blok := (panjang + hLen - 1) / hLen
	hasil := make([]byte, 0, blok*hLen)
	var idx [4]byte
	for i := 1; i <= blok; i++ {
		prf.Reset()
		prf.Write(garam)
		binary.BigEndian.PutUint32(idx[:], uint32(i))
		prf.Write(idx[:])
		u := prf.Sum(nil)
		t := append([]byte(nil), u...)
		for j := 1; j < iterasi; j++ {
			prf.Reset()
			prf.Write(u)
			u = prf.Sum(u[:0])
			for k := range t {
				t[k] ^= u[k]
			}
		}
		hasil = append(hasil, t...)
	}
	return hasil[:panjang]
}
