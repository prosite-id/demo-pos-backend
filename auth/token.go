package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// MinPanjangRahasia adalah panjang minimum AUTH_SECRET (byte).
const MinPanjangRahasia = 32

var (
	ErrRahasiaPendek    = errors.New("auth: rahasia token minimal 32 byte")
	ErrTokenInvalid     = errors.New("auth: token tidak valid")
	ErrTokenKedaluwarsa = errors.New("auth: token kedaluwarsa")
)

// Token hanya membawa ID pengguna dan masa berlaku. Peran, cabang, dan status aktif
// selalu dibaca ulang dari Store pada setiap request supaya perubahan hak akses atau
// penonaktifan akun langsung berlaku.
type klaim struct {
	Sub int64 `json:"sub"`
	Exp int64 `json:"exp"`
}

// Penanda menandatangani dan memverifikasi token sesi (HMAC-SHA256).
type Penanda struct {
	rahasia []byte
	now     func() time.Time
}

func NewPenanda(rahasia string) (*Penanda, error) {
	if len(rahasia) < MinPanjangRahasia {
		return nil, ErrRahasiaPendek
	}
	return &Penanda{rahasia: []byte(rahasia), now: time.Now}, nil
}

var enkode = base64.RawURLEncoding

func (p *Penanda) tanda(data string) []byte {
	m := hmac.New(sha256.New, p.rahasia)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// Buat menerbitkan token untuk pengguna dengan masa berlaku ttl.
func (p *Penanda) Buat(penggunaID int64, ttl time.Duration) (string, time.Time) {
	exp := p.now().Add(ttl)
	isi, _ := json.Marshal(klaim{Sub: penggunaID, Exp: exp.Unix()})
	data := enkode.EncodeToString(isi)
	return data + "." + enkode.EncodeToString(p.tanda(data)), exp
}

// Verifikasi memeriksa tanda tangan dan masa berlaku, lalu mengembalikan ID pengguna.
func (p *Penanda) Verifikasi(token string) (int64, error) {
	data, sig, ok := strings.Cut(token, ".")
	if !ok {
		return 0, ErrTokenInvalid
	}
	sigBytes, err := enkode.DecodeString(sig)
	if err != nil || !hmac.Equal(sigBytes, p.tanda(data)) {
		return 0, ErrTokenInvalid
	}
	isi, err := enkode.DecodeString(data)
	if err != nil {
		return 0, ErrTokenInvalid
	}
	var k klaim
	if err := json.Unmarshal(isi, &k); err != nil || k.Sub <= 0 {
		return 0, ErrTokenInvalid
	}
	if !p.now().Before(time.Unix(k.Exp, 0)) {
		return 0, ErrTokenKedaluwarsa
	}
	return k.Sub, nil
}
