package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"app/auth"
)

var wibZone = time.FixedZone("WIB", 7*3600)

type idempItem struct {
	status int
	body   []byte
}

type compatServer struct {
	db     *sql.DB
	l      *auth.Layanan
	next   http.Handler
	idemMu sync.Mutex
	idem   map[string]idempItem
}

func newCompatHandler(db *sql.DB, l *auth.Layanan, next http.Handler) http.Handler {
	c := &compatServer{
		db:   db,
		l:    l,
		next: next,
		idem: make(map[string]idempItem),
	}
	mux := http.NewServeMux()

	mux.HandleFunc("POST /api/auth/login", c.login)

	mux.Handle("GET /api/cabang", c.wajib(auth.PeranOwner, c.daftarCabang))
	mux.Handle("POST /api/cabang", c.wajib(auth.PeranOwner, c.buatCabang))
	mux.Handle("PATCH /api/cabang/{id}", c.wajib(auth.PeranOwner, c.ubahCabang))
	mux.Handle("GET /api/cabang/{id}/terminal", c.wajib(auth.PeranOwner, c.daftarTerminal))
	mux.Handle("POST /api/cabang/{id}/terminal", c.wajib(auth.PeranOwner, c.buatTerminal))
	mux.Handle("PATCH /api/terminal/{id}", c.wajib(auth.PeranOwner, c.ubahTerminal))

	mux.Handle("GET /api/pengguna", c.wajib(auth.PeranOwner, c.daftarPengguna))
	mux.Handle("POST /api/pengguna", c.wajib(auth.PeranOwner, c.buatPengguna))
	mux.Handle("PATCH /api/pengguna/{id}", c.wajib(auth.PeranOwner, c.ubahPengguna))
	mux.Handle("PUT /api/pengguna/{id}/pin", c.wajib(auth.PeranOwner, c.aturPin))

	mux.Handle("GET /api/produk/cari", c.wajibLogin(c.cariProduk))
	mux.Handle("GET /api/produk", c.wajib(auth.PeranOwner, c.daftarProduk))
	mux.Handle("POST /api/produk", c.wajib(auth.PeranOwner, c.buatProduk))
	mux.Handle("PATCH /api/produk/{id}", c.wajib(auth.PeranOwner, c.ubahProduk))

	mux.Handle("GET /api/shift/aktif", c.wajib(auth.PeranKasir, c.shiftAktif))
	mux.Handle("POST /api/shift/buka", c.wajib(auth.PeranKasir, c.bukaShift))
	mux.Handle("POST /api/shift/{id}/tutup", c.wajib(auth.PeranKasir, c.tutupShift))

	mux.Handle("POST /api/transaksi/bayar", c.wajib(auth.PeranKasir, c.bayar))
	mux.Handle("GET /api/transaksi/tahan", c.wajib(auth.PeranKasir, c.daftarTahan))
	mux.Handle("POST /api/transaksi/tahan", c.wajib(auth.PeranKasir, c.tahanTransaksi))
	mux.Handle("POST /api/transaksi/tahan/{id}/lanjut", c.wajib(auth.PeranKasir, c.lanjutTahan))
	mux.Handle("GET /api/transaksi", c.wajibLogin(c.riwayatTransaksi))

	mux.Handle("GET /api/stok/minimum", c.wajibLogin(c.stokMinimum))
	mux.Handle("GET /api/stok/mutasi", c.wajibLogin(c.riwayatMutasi))
	mux.Handle("GET /api/stok", c.wajibLogin(c.daftarStok))
	mux.Handle("POST /api/stok/masuk", c.wajibLogin(c.stokMasuk))
	mux.Handle("POST /api/stok/opname", c.wajibLogin(c.stokOpname))
	mux.Handle("GET /api/transfer/tujuan", c.wajibLogin(c.transferTujuan))
	mux.Handle("GET /api/transfer", c.wajibLogin(c.daftarTransfer))
	mux.Handle("POST /api/transfer", c.wajibLogin(c.kirimTransfer))
	mux.Handle("POST /api/transfer/{id}/terima", c.wajibLogin(c.terimaTransfer))

	mux.Handle("GET /api/void-refund", c.wajibLogin(c.daftarVoidRefund))
	mux.Handle("POST /api/void-refund/{id}/{aksi}", c.wajibLogin(c.putuskanVoidRefund))

	mux.Handle("GET /api/supplier", c.wajibLogin(c.daftarSupplier))
	mux.Handle("POST /api/supplier", c.wajibLogin(c.buatSupplier))
	mux.Handle("GET /api/po/barang", c.wajibLogin(c.daftarBarangPO))
	mux.Handle("GET /api/po", c.wajibLogin(c.daftarPO))
	mux.Handle("POST /api/po", c.wajibLogin(c.buatPO))
	mux.Handle("POST /api/po/{id}/terima", c.wajibLogin(c.terimaPO))

	mux.Handle("GET /api/promo", c.wajib(auth.PeranOwner, c.daftarPromo))
	mux.Handle("POST /api/promo", c.wajib(auth.PeranOwner, c.buatPromo))
	mux.Handle("PATCH /api/promo/{id}", c.wajib(auth.PeranOwner, c.ubahPromo))
	mux.Handle("GET /api/dashboard", c.wajib(auth.PeranOwner, c.dashboard))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c.handles(r) {
			mux.ServeHTTP(w, r)
			return
		}
		c.next.ServeHTTP(w, r)
	})
}

func (c *compatServer) handles(r *http.Request) bool {
	p := r.URL.Path
	switch {
	case r.Method == http.MethodPost && p == "/api/auth/login":
		return true
	case p == "/api/cabang" || strings.HasPrefix(p, "/api/terminal/"):
		return true
	case strings.HasPrefix(p, "/api/cabang/"):
		if strings.Contains(p, "/terminal") || strings.Count(p, "/") == 3 {
			return true
		}
		return false
	case p == "/api/pengguna" || strings.HasPrefix(p, "/api/pengguna/"):
		return true
	case p == "/api/produk" || p == "/api/produk/cari":
		return true
	case strings.Count(p, "/") == 3 && strings.HasPrefix(p, "/api/produk/") && r.Method == http.MethodPatch:
		return true
	case strings.HasPrefix(p, "/api/shift/"):
		return true
	case p == "/api/transaksi" || strings.HasPrefix(p, "/api/transaksi/"):
		return true
	case p == "/api/stok" || strings.HasPrefix(p, "/api/stok/"):
		return true
	case p == "/api/transfer" || strings.HasPrefix(p, "/api/transfer/"):
		return true
	case p == "/api/void-refund" || strings.HasPrefix(p, "/api/void-refund/"):
		return true
	case p == "/api/supplier" || p == "/api/po" || strings.HasPrefix(p, "/api/po/"):
		return true
	case p == "/api/promo" || strings.HasPrefix(p, "/api/promo/"):
		return true
	case p == "/api/dashboard":
		return true
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func decodeJSON(r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<20)
	return json.NewDecoder(r.Body).Decode(dst)
}

func (c *compatServer) wajibLogin(fn func(http.ResponseWriter, *http.Request, *auth.Pengguna)) http.Handler {
	return c.l.WajibLogin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := auth.PenggunaDari(r.Context())
		if u == nil {
			writeErr(w, http.StatusUnauthorized, "perlu login")
			return
		}
		fn(w, r, u)
	}))
}

func (c *compatServer) wajib(role auth.Peran, fn func(http.ResponseWriter, *http.Request, *auth.Pengguna)) http.Handler {
	return c.wajibLogin(func(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
		if u.Peran != role {
			writeErr(w, http.StatusForbidden, "peran Anda tidak berhak melakukan ini")
			return
		}
		fn(w, r, u)
	})
}

func (c *compatServer) checkIdem(w http.ResponseWriter, scope string, u *auth.Pengguna, key string) (string, bool) {
	k := strings.TrimSpace(key)
	if k == "" {
		return "", false
	}
	full := fmt.Sprintf("%s:%d:%s", scope, u.ID, k)
	c.idemMu.Lock()
	it, ok := c.idem[full]
	c.idemMu.Unlock()
	if ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(it.status)
		_, _ = w.Write(it.body)
		return full, true
	}
	return full, false
}

func (c *compatServer) saveAndWrite(w http.ResponseWriter, fullKey string, status int, v any) {
	b, _ := json.Marshal(v)
	if fullKey != "" {
		c.idemMu.Lock()
		c.idem[fullKey] = idempItem{status: status, body: b}
		c.idemMu.Unlock()
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func (c *compatServer) branchFor(ctx context.Context, u *auth.Pengguna) (int64, error) {
	if u.CabangID != nil {
		return *u.CabangID, nil
	}
	var id int64
	err := c.db.QueryRowContext(ctx, `SELECT id FROM cabang WHERE aktif = true ORDER BY id LIMIT 1`).Scan(&id)
	return id, err
}

func nextNomor(ctx context.Context, tx *sql.Tx, cabangID int64, jenis string, now time.Time) (string, error) {
	w := now.In(wibZone)
	periode := w.Format("0601")
	prefix := "PO"
	switch jenis {
	case "transaksi":
		periode = w.Format("060102")
		prefix = "TRX"
	case "transfer":
		prefix = "TRF"
	case "opname":
		prefix = "OPN"
	}
	var kode string
	if err := tx.QueryRowContext(ctx, `SELECT kode FROM cabang WHERE id = $1`, cabangID).Scan(&kode); err != nil {
		return "", err
	}
	var urut int
	err := tx.QueryRowContext(ctx, `
		INSERT INTO urutan_dokumen (cabang_id, jenis, periode, terakhir)
		VALUES ($1, $2, $3, 1)
		ON CONFLICT (cabang_id, jenis, periode) DO UPDATE SET terakhir = urutan_dokumen.terakhir + 1
		RETURNING terakhir`, cabangID, jenis, periode).Scan(&urut)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s-%s-%s-%04d", prefix, kode, periode, urut), nil
}

func (c *compatServer) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Cabang   string `json:"cabang"`
		Terminal string `json:"terminal"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "permintaan tidak valid")
		return
	}
	uName := strings.TrimSpace(req.Username)
	if uName == "" || req.Password == "" {
		writeErr(w, http.StatusBadRequest, "nama pengguna dan kata sandi wajib diisi")
		return
	}
	token, exp, u, err := c.l.Login(r.Context(), uName, req.Password)
	var terkunci *auth.TerkunciError
	switch {
	case errors.As(err, &terkunci):
		writeErr(w, http.StatusTooManyRequests, terkunci.Error())
		return
	case errors.Is(err, auth.ErrKredensial):
		writeErr(w, http.StatusUnauthorized, "Nama pengguna atau kata sandi salah.")
		return
	case errors.Is(err, auth.ErrSibuk):
		writeErr(w, http.StatusServiceUnavailable, "Server sibuk, coba lagi sebentar.")
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "Terjadi kesalahan server.")
		return
	}
	if c.db != nil && strings.TrimSpace(req.Cabang) != "" {
		var cabID int64
		err = c.db.QueryRowContext(r.Context(), `SELECT id FROM cabang WHERE lower(nama) = lower($1) AND aktif = true`, strings.TrimSpace(req.Cabang)).Scan(&cabID)
		if err != nil || !u.BolehCabang(cabID) {
			writeErr(w, http.StatusForbidden, "Akun Anda tidak berhak masuk ke cabang ini.")
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"token":       token,
		"kedaluwarsa": exp.UTC().Format(time.RFC3339),
		"pengguna": map[string]any{
			"id":       strconv.FormatInt(u.ID, 10),
			"nama":     u.NamaLengkap,
			"username": u.NamaPengguna,
			"peran":    u.Peran,
		},
	})
}

func (c *compatServer) daftarCabang(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	rows, err := c.db.QueryContext(r.Context(), `SELECT id, nama, COALESCE(alamat,''), aktif FROM cabang ORDER BY id`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id int64
		var nama, alamat string
		var aktif bool
		if err := rows.Scan(&id, &nama, &alamat, &aktif); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, map[string]any{"id": strconv.FormatInt(id, 10), "nama": nama, "alamat": alamat, "aktif": aktif})
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *compatServer) buatCabang(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	var req struct {
		Nama   string `json:"nama"`
		Alamat string `json:"alamat"`
	}
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.Nama) == "" {
		writeErr(w, http.StatusUnprocessableEntity, "Nama cabang wajib diisi.")
		return
	}
	nama := strings.TrimSpace(req.Nama)
	alamat := strings.TrimSpace(req.Alamat)
	tx, err := c.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback()
	var cnt int
	_ = tx.QueryRowContext(r.Context(), `SELECT count(*) FROM cabang`).Scan(&cnt)
	kode := fmt.Sprintf("CBG%02d", cnt+1)
	var id int64
	if err := tx.QueryRowContext(r.Context(), `INSERT INTO cabang (kode, nama, alamat) VALUES ($1, $2, $3) RETURNING id`, kode, nama, alamat).Scan(&id); err != nil {
		writeErr(w, http.StatusConflict, "Cabang gagal dibuat: "+err.Error())
		return
	}
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO produk_cabang (cabang_id, produk_id, stok, stok_minimum) SELECT $1, id, 0, 5 FROM produk ON CONFLICT DO NOTHING`, id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": strconv.FormatInt(id, 10), "nama": nama, "alamat": alamat, "aktif": true})
}

func (c *compatServer) ubahCabang(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusNotFound, "Cabang tidak ditemukan.")
		return
	}
	var req struct {
		Nama   *string `json:"nama"`
		Alamat *string `json:"alamat"`
		Aktif  *bool   `json:"aktif"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "permintaan tidak valid")
		return
	}
	var nama, alamat string
	var aktif bool
	err = c.db.QueryRowContext(r.Context(), `
		UPDATE cabang
		SET nama = COALESCE(NULLIF(TRIM($2), ''), nama),
		    alamat = COALESCE($3, alamat),
		    aktif = COALESCE($4, aktif)
		WHERE id = $1
		RETURNING nama, COALESCE(alamat,''), aktif`, id, strVal(req.Nama), req.Alamat, req.Aktif).Scan(&nama, &alamat, &aktif)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Cabang tidak ditemukan.")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": strconv.FormatInt(id, 10), "nama": nama, "alamat": alamat, "aktif": aktif})
}

func (c *compatServer) daftarTerminal(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	cabID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || cabID <= 0 {
		writeErr(w, http.StatusNotFound, "Cabang tidak ditemukan.")
		return
	}
	rows, err := c.db.QueryContext(r.Context(), `SELECT id, nama, aktif FROM terminal_kasir WHERE cabang_id = $1 ORDER BY id`, cabID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id int64
		var nama string
		var aktif bool
		if err := rows.Scan(&id, &nama, &aktif); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, map[string]any{"id": strconv.FormatInt(id, 10), "nama": nama, "aktif": aktif})
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *compatServer) buatTerminal(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	cabID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || cabID <= 0 {
		writeErr(w, http.StatusNotFound, "Cabang tidak ditemukan.")
		return
	}
	var req struct {
		Nama string `json:"nama"`
	}
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.Nama) == "" {
		writeErr(w, http.StatusUnprocessableEntity, "Nama terminal wajib diisi.")
		return
	}
	nama := strings.TrimSpace(req.Nama)
	var id int64
	if err := c.db.QueryRowContext(r.Context(), `INSERT INTO terminal_kasir (cabang_id, nama) VALUES ($1, $2) RETURNING id`, cabID, nama).Scan(&id); err != nil {
		writeErr(w, http.StatusConflict, "Terminal gagal dibuat: "+err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": strconv.FormatInt(id, 10), "nama": nama, "aktif": true})
}

func (c *compatServer) ubahTerminal(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusNotFound, "Terminal tidak ditemukan.")
		return
	}
	var req struct {
		Nama  *string `json:"nama"`
		Aktif *bool   `json:"aktif"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "permintaan tidak valid")
		return
	}
	var nama string
	var aktif bool
	err = c.db.QueryRowContext(r.Context(), `
		UPDATE terminal_kasir
		SET nama = COALESCE(NULLIF(TRIM($2), ''), nama),
		    aktif = COALESCE($3, aktif)
		WHERE id = $1
		RETURNING nama, aktif`, id, strVal(req.Nama), req.Aktif).Scan(&nama, &aktif)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Terminal tidak ditemukan.")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": strconv.FormatInt(id, 10), "nama": nama, "aktif": aktif})
}

func (c *compatServer) daftarPengguna(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	rows, err := c.db.QueryContext(r.Context(), `SELECT id, nama_lengkap, nama_pengguna, peran, aktif, (pin_hash IS NOT NULL AND pin_hash <> '') FROM pengguna ORDER BY id`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id int64
		var nama, uname, peran string
		var aktif, punyaPin bool
		if err := rows.Scan(&id, &nama, &uname, &peran, &aktif, &punyaPin); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, map[string]any{"id": strconv.FormatInt(id, 10), "nama": nama, "username": uname, "peran": peran, "aktif": aktif, "punyaPin": punyaPin})
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *compatServer) buatPengguna(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	var req struct {
		Nama     string `json:"nama"`
		Username string `json:"username"`
		Password string `json:"password"`
		Peran    string `json:"peran"`
		Pin      string `json:"pin"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "permintaan tidak valid")
		return
	}
	nama, uname := strings.TrimSpace(req.Nama), strings.TrimSpace(req.Username)
	peran := auth.Peran(req.Peran)
	if nama == "" || len(uname) < 3 || req.Password == "" || !peran.Valid() {
		writeErr(w, http.StatusUnprocessableEntity, "Isian pengguna tidak valid.")
		return
	}
	if peran == auth.PeranKepalaToko && strings.TrimSpace(req.Pin) == "" {
		writeErr(w, http.StatusUnprocessableEntity, "Kepala Toko wajib memiliki PIN supervisor.")
		return
	}
	hashPW, err := c.l.HashSandi(req.Password)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var pinHash *string
	if strings.TrimSpace(req.Pin) != "" {
		h, err := c.l.HashSandi(strings.TrimSpace(req.Pin))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		pinHash = &h
	}
	var cabID *int64
	if peran != auth.PeranOwner {
		var cid int64
		if err := c.db.QueryRowContext(r.Context(), `SELECT id FROM cabang WHERE aktif = true ORDER BY id LIMIT 1`).Scan(&cid); err != nil {
			writeErr(w, http.StatusConflict, "Belum ada cabang aktif.")
			return
		}
		cabID = &cid
	}
	var id int64
	err = c.db.QueryRowContext(r.Context(), `
		INSERT INTO pengguna (nama_pengguna, nama_lengkap, kata_sandi_hash, pin_hash, peran, cabang_id)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`, uname, nama, hashPW, pinHash, string(peran), cabID).Scan(&id)
	if err != nil {
		writeErr(w, http.StatusConflict, "Username sudah digunakan atau data tidak valid.")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": strconv.FormatInt(id, 10), "nama": nama, "username": uname, "peran": string(peran), "aktif": true, "punyaPin": pinHash != nil})
}

func (c *compatServer) ubahPengguna(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusNotFound, "Pengguna tidak ditemukan.")
		return
	}
	var req struct {
		Peran *string `json:"peran"`
		Aktif *bool   `json:"aktif"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "permintaan tidak valid")
		return
	}
	var nama, uname, peran string
	var aktif, punyaPin bool
	err = c.db.QueryRowContext(r.Context(), `
		UPDATE pengguna
		SET peran = COALESCE(NULLIF($2, ''), peran),
		    aktif = COALESCE($3, aktif)
		WHERE id = $1
		RETURNING nama_lengkap, nama_pengguna, peran, aktif, (pin_hash IS NOT NULL AND pin_hash <> '')`,
		id, strVal(req.Peran), req.Aktif).Scan(&nama, &uname, &peran, &aktif, &punyaPin)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Pengguna tidak ditemukan.")
		return
	}
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": strconv.FormatInt(id, 10), "nama": nama, "username": uname, "peran": peran, "aktif": aktif, "punyaPin": punyaPin})
}

func (c *compatServer) aturPin(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusNotFound, "Pengguna tidak ditemukan.")
		return
	}
	var req struct {
		Pin string `json:"pin"`
	}
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.Pin) == "" {
		writeErr(w, http.StatusUnprocessableEntity, "PIN wajib diisi.")
		return
	}
	h, err := c.l.HashSandi(strings.TrimSpace(req.Pin))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var nama, uname, peran string
	var aktif bool
	err = c.db.QueryRowContext(r.Context(), `UPDATE pengguna SET pin_hash = $2 WHERE id = $1 RETURNING nama_lengkap, nama_pengguna, peran, aktif`, id, h).Scan(&nama, &uname, &peran, &aktif)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Pengguna tidak ditemukan.")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": strconv.FormatInt(id, 10), "nama": nama, "username": uname, "peran": peran, "aktif": aktif, "punyaPin": true})
}

func (c *compatServer) daftarProduk(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	rows, err := c.db.QueryContext(r.Context(), `
		SELECT p.id, p.barcode, p.nama, p.harga_beli, p.harga_jual,
		       COALESCE((SELECT pc.stok_minimum FROM produk_cabang pc WHERE pc.produk_id = p.id ORDER BY pc.cabang_id LIMIT 1), 0),
		       p.aktif
		FROM produk p ORDER BY p.id`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, beli, jual int64
		var stokMin int
		var barcode, nama string
		var aktif bool
		if err := rows.Scan(&id, &barcode, &nama, &beli, &jual, &stokMin, &aktif); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, map[string]any{
			"id": strconv.FormatInt(id, 10), "barcode": barcode, "nama": nama,
			"hargaBeli": beli, "hargaJual": jual, "stokMin": stokMin, "aktif": aktif,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *compatServer) buatProduk(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	var req struct {
		Barcode   string `json:"barcode"`
		Nama      string `json:"nama"`
		HargaJual int64  `json:"hargaJual"`
		StokMin   int    `json:"stokMin"`
	}
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.Barcode) == "" || strings.TrimSpace(req.Nama) == "" || req.HargaJual < 0 || req.StokMin < 0 {
		writeErr(w, http.StatusUnprocessableEntity, "Data produk tidak valid.")
		return
	}
	barcode, nama := strings.TrimSpace(req.Barcode), strings.TrimSpace(req.Nama)
	tx, err := c.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback()
	var id int64
	if err := tx.QueryRowContext(r.Context(), `INSERT INTO produk (barcode, nama, harga_jual) VALUES ($1, $2, $3) RETURNING id`, barcode, nama, req.HargaJual).Scan(&id); err != nil {
		writeErr(w, http.StatusConflict, "Barcode sudah digunakan.")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO produk_cabang (cabang_id, produk_id, stok, stok_minimum) SELECT id, $1, 0, $2 FROM cabang`, id, req.StokMin); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": strconv.FormatInt(id, 10), "barcode": barcode, "nama": nama, "hargaBeli": 0, "hargaJual": req.HargaJual, "stokMin": req.StokMin, "aktif": true})
}

func (c *compatServer) ubahProduk(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusNotFound, "Produk tidak ditemukan.")
		return
	}
	var req struct {
		HargaJual *int64 `json:"hargaJual"`
		StokMin   *int   `json:"stokMin"`
		Aktif     *bool  `json:"aktif"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "permintaan tidak valid")
		return
	}
	tx, err := c.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback()
	var barcode, nama string
	var beli, jual int64
	var aktif bool
	err = tx.QueryRowContext(r.Context(), `
		UPDATE produk
		SET harga_jual = COALESCE($2, harga_jual),
		    aktif = COALESCE($3, aktif),
		    diubah_pada = now()
		WHERE id = $1
		RETURNING barcode, nama, harga_beli, harga_jual, aktif`, id, req.HargaJual, req.Aktif).Scan(&barcode, &nama, &beli, &jual, &aktif)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Produk tidak ditemukan.")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if req.StokMin != nil {
		if _, err := tx.ExecContext(r.Context(), `UPDATE produk_cabang SET stok_minimum = $2 WHERE produk_id = $1`, id, *req.StokMin); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	var stokMin int
	_ = tx.QueryRowContext(r.Context(), `SELECT COALESCE(stok_minimum, 0) FROM produk_cabang WHERE produk_id = $1 ORDER BY cabang_id LIMIT 1`, id).Scan(&stokMin)
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": strconv.FormatInt(id, 10), "barcode": barcode, "nama": nama, "hargaBeli": beli, "hargaJual": jual, "stokMin": stokMin, "aktif": aktif})
}

func (c *compatServer) cariProduk(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	cabID, err := c.branchFor(r.Context(), u)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	rows, err := c.db.QueryContext(r.Context(), `
		SELECT p.id, p.barcode, p.nama, COALESCE(pc.harga_jual, p.harga_jual), p.aktif
		FROM produk p
		LEFT JOIN produk_cabang pc ON pc.produk_id = p.id AND pc.cabang_id = $1
		WHERE p.aktif = true AND ($2 = '' OR p.barcode = $2 OR p.nama ILIKE '%' || $2 || '%' OR p.barcode ILIKE '%' || $2 || '%')
		ORDER BY (p.barcode = $2) DESC, p.nama
		LIMIT 20`, cabID, q)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, harga int64
		var barcode, nama string
		var aktif bool
		if err := rows.Scan(&id, &barcode, &nama, &harga, &aktif); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, map[string]any{"id": strconv.FormatInt(id, 10), "barcode": barcode, "nama": nama, "hargaJual": harga, "aktif": aktif})
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *compatServer) shiftView(ctx context.Context, shiftID int64) (map[string]any, error) {
	var id, kasAwal int64
	var kasir, terminal string
	var dibuka time.Time
	var ditutup sql.NullTime
	var kasAkhir sql.NullInt64
	err := c.db.QueryRowContext(ctx, `
		SELECT s.id, p.nama_lengkap, t.nama, s.dibuka_pada, s.ditutup_pada, s.kas_awal, s.kas_akhir
		FROM shift s
		JOIN pengguna p ON p.id = s.kasir_id
		JOIN terminal_kasir t ON t.id = s.terminal_id
		WHERE s.id = $1`, shiftID).Scan(&id, &kasir, &terminal, &dibuka, &ditutup, &kasAwal, &kasAkhir)
	if err != nil {
		return nil, err
	}
	var jmlTrx, ditahan int
	_ = c.db.QueryRowContext(ctx, `
		SELECT count(*) FILTER (WHERE status <> 'ditahan'),
		       count(*) FILTER (WHERE status = 'ditahan')
		FROM transaksi WHERE shift_id = $1`, id).Scan(&jmlTrx, &ditahan)
	res := map[string]any{
		"id":              strconv.FormatInt(id, 10),
		"kasir":           kasir,
		"terminal":        terminal,
		"dibukaPada":      dibuka.UTC().Format(time.RFC3339),
		"modalAwal":       kasAwal,
		"jumlahTransaksi": jmlTrx,
		"ditahan":         ditahan,
	}
	if ditutup.Valid {
		var masukTunai int64
		_ = c.db.QueryRowContext(ctx, `
			SELECT COALESCE(SUM(pb.nominal - pb.kembalian), 0)
			FROM pembayaran pb
			JOIN transaksi t ON t.id = pb.transaksi_id
			WHERE t.shift_id = $1 AND t.status = 'selesai' AND pb.metode = 'tunai'`, id).Scan(&masukTunai)
		diharapkan := kasAwal + masukTunai
		res["ditutupPada"] = ditutup.Time.UTC().Format(time.RFC3339)
		res["kasAkhir"] = kasAkhir.Int64
		res["kasDiharapkan"] = diharapkan
		res["selisih"] = kasAkhir.Int64 - diharapkan
	}
	return res, nil
}

func (c *compatServer) shiftAktif(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	var id int64
	err := c.db.QueryRowContext(r.Context(), `SELECT id FROM shift WHERE kasir_id = $1 AND ditutup_pada IS NULL ORDER BY id DESC LIMIT 1`, u.ID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Belum ada shift terbuka.")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	v, err := c.shiftView(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (c *compatServer) bukaShift(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	var req struct {
		Terminal  string `json:"terminal"`
		ModalAwal int64  `json:"modalAwal"`
	}
	if err := decodeJSON(r, &req); err != nil || req.ModalAwal < 0 {
		writeErr(w, http.StatusUnprocessableEntity, "Modal awal tidak valid.")
		return
	}
	cabID, err := c.branchFor(r.Context(), u)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var termID int64
	termNama := strings.TrimSpace(req.Terminal)
	if termNama != "" {
		err = c.db.QueryRowContext(r.Context(), `SELECT id FROM terminal_kasir WHERE cabang_id = $1 AND lower(nama) = lower($2) AND aktif = true`, cabID, termNama).Scan(&termID)
	}
	if termNama == "" || err != nil {
		err = c.db.QueryRowContext(r.Context(), `SELECT id FROM terminal_kasir WHERE cabang_id = $1 AND aktif = true ORDER BY id LIMIT 1`, cabID).Scan(&termID)
	}
	if err != nil {
		writeErr(w, http.StatusConflict, "Terminal kasir aktif tidak ditemukan.")
		return
	}
	var id int64
	err = c.db.QueryRowContext(r.Context(), `INSERT INTO shift (cabang_id, terminal_id, kasir_id, kas_awal) VALUES ($1, $2, $3, $4) RETURNING id`, cabID, termID, u.ID, req.ModalAwal).Scan(&id)
	if err != nil {
		writeErr(w, http.StatusConflict, "Shift sudah terbuka pada kasir atau terminal ini.")
		return
	}
	v, err := c.shiftView(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

func (c *compatServer) tutupShift(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusNotFound, "Shift tidak ditemukan.")
		return
	}
	var req struct {
		KasAkhir int64 `json:"kasAkhir"`
	}
	if err := decodeJSON(r, &req); err != nil || req.KasAkhir < 0 {
		writeErr(w, http.StatusUnprocessableEntity, "Kas akhir tidak valid.")
		return
	}
	res, err := c.db.ExecContext(r.Context(), `UPDATE shift SET ditutup_pada = now(), kas_akhir = $2 WHERE id = $1 AND kasir_id = $3 AND ditutup_pada IS NULL`, id, req.KasAkhir, u.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeErr(w, http.StatusConflict, "Shift tidak ditemukan atau sudah ditutup.")
		return
	}
	v, err := c.shiftView(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (c *compatServer) bayar(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	var req struct {
		Kunci     string `json:"kunci"`
		Item      []struct {
			ProdukID string `json:"produkId"`
			Qty      int    `json:"qty"`
		} `json:"item"`
		Metode    string `json:"metode"`
		Nominal   int64  `json:"nominal"`
		Referensi string `json:"referensi"`
	}
	if err := decodeJSON(r, &req); err != nil || len(req.Item) == 0 {
		writeErr(w, http.StatusUnprocessableEntity, "Item keranjang wajib diisi.")
		return
	}
	if req.Metode != "tunai" && req.Metode != "qris" && req.Metode != "transfer" {
		writeErr(w, http.StatusUnprocessableEntity, "Metode pembayaran tidak valid.")
		return
	}
	fullKey, hit := c.checkIdem(w, "bayar", u, req.Kunci)
	if hit {
		return
	}
	tx, err := c.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback()

	var shiftID, cabID int64
	if err := tx.QueryRowContext(r.Context(), `SELECT id, cabang_id FROM shift WHERE kasir_id = $1 AND ditutup_pada IS NULL ORDER BY id DESC LIMIT 1`, u.ID).Scan(&shiftID, &cabID); err != nil {
		writeErr(w, http.StatusConflict, "Buka shift kasir terlebih dahulu sebelum memproses transaksi.")
		return
	}
	type lineItem struct {
		prodID    int64
		qty       int
		stok      int
		hargaJual int64
		hargaBeli int64
		promoID   sql.NullInt64
		diskon    int64
	}
	lines := make([]lineItem, 0, len(req.Item))
	var subtotal, totalDiskon int64
	today := time.Now().In(wibZone).Format("2006-01-02")
	for _, it := range req.Item {
		pid, err := strconv.ParseInt(it.ProdukID, 10, 64)
		if err != nil || pid <= 0 || it.Qty <= 0 {
			writeErr(w, http.StatusUnprocessableEntity, "Item produk atau qty tidak valid.")
			return
		}
		var stok int
		var hargaJual, hargaBeli int64
		err = tx.QueryRowContext(r.Context(), `
			SELECT pc.stok, COALESCE(pc.harga_jual, p.harga_jual), p.harga_beli
			FROM produk_cabang pc
			JOIN produk p ON p.id = pc.produk_id
			WHERE pc.cabang_id = $1 AND pc.produk_id = $2
			FOR UPDATE`, cabID, pid).Scan(&stok, &hargaJual, &hargaBeli)
		if err != nil {
			writeErr(w, http.StatusNotFound, "Produk tidak ditemukan di cabang ini.")
			return
		}
		if stok < it.Qty {
			writeErr(w, http.StatusConflict, fmt.Sprintf("Stok produk tidak mencukupi (tersisa %d).", stok))
			return
		}
		var promoID sql.NullInt64
		var tipePromo string
		var nilaiPromo int64
		var diskonUnit int64
		errP := tx.QueryRowContext(r.Context(), `
			SELECT id, tipe, nilai FROM promo
			WHERE produk_id = $1 AND aktif = true AND (cabang_id IS NULL OR cabang_id = $2) AND $3::date BETWEEN mulai AND selesai
			ORDER BY id DESC LIMIT 1`, pid, cabID, today).Scan(&promoID, &tipePromo, &nilaiPromo)
		if errP == nil {
			if tipePromo == "persen" {
				diskonUnit = hargaJual * nilaiPromo / 100
			} else {
				diskonUnit = nilaiPromo
			}
			if diskonUnit > hargaJual {
				diskonUnit = hargaJual
			}
		}
		lineSub := int64(it.Qty) * hargaJual
		lineDiskon := int64(it.Qty) * diskonUnit
		subtotal += lineSub
		totalDiskon += lineDiskon
		lines = append(lines, lineItem{prodID: pid, qty: it.Qty, stok: stok, hargaJual: hargaJual, hargaBeli: hargaBeli, promoID: promoID, diskon: lineDiskon})
	}
	total := subtotal - totalDiskon
	if req.Metode == "tunai" && req.Nominal < total {
		writeErr(w, http.StatusUnprocessableEntity, "Nominal tunai kurang dari total transaksi.")
		return
	}
	if req.Metode != "tunai" && (req.Nominal != total || strings.TrimSpace(req.Referensi) == "") {
		writeErr(w, http.StatusUnprocessableEntity, "Nominal dan nomor referensi non-tunai harus sesuai.")
		return
	}
	kembalian := int64(0)
	if req.Metode == "tunai" {
		kembalian = req.Nominal - total
	}
	now := time.Now()
	nomor, err := nextNomor(r.Context(), tx, cabID, "transaksi", now)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var trxID int64
	err = tx.QueryRowContext(r.Context(), `
		INSERT INTO transaksi (cabang_id, nomor, shift_id, kasir_id, status, subtotal, diskon, total, dibayar_pada)
		VALUES ($1, $2, $3, $4, 'selesai', $5, $6, $7, $8) RETURNING id`,
		cabID, nomor, shiftID, u.ID, subtotal, totalDiskon, total, now).Scan(&trxID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var refPtr *string
	if strings.TrimSpace(req.Referensi) != "" {
		s := strings.TrimSpace(req.Referensi)
		refPtr = &s
	}
	if _, err := tx.ExecContext(r.Context(), `
		INSERT INTO pembayaran (transaksi_id, metode, nominal, kembalian, no_referensi)
		VALUES ($1, $2, $3, $4, $5)`, trxID, req.Metode, req.Nominal, kembalian, refPtr); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	for _, ln := range lines {
		if _, err := tx.ExecContext(r.Context(), `
			INSERT INTO transaksi_item (cabang_id, transaksi_id, produk_id, promo_id, qty, harga_jual, harga_beli, diskon)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			cabID, trxID, ln.prodID, ln.promoID, ln.qty, ln.hargaJual, ln.hargaBeli, ln.diskon); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		stokBaru := ln.stok - ln.qty
		if _, err := tx.ExecContext(r.Context(), `UPDATE produk_cabang SET stok = $3 WHERE cabang_id = $1 AND produk_id = $2`, cabID, ln.prodID, stokBaru); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if _, err := tx.ExecContext(r.Context(), `
			INSERT INTO mutasi_stok (cabang_id, produk_id, jenis, qty, stok_setelah, transaksi_id, catatan, dibuat_oleh)
			VALUES ($1, $2, 'penjualan', $3, $4, $5, $6, $7)`,
			cabID, ln.prodID, -ln.qty, stokBaru, trxID, nomor, u.ID); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	c.saveAndWrite(w, fullKey, http.StatusCreated, map[string]any{
		"id":          strconv.FormatInt(trxID, 10),
		"nomor":       nomor,
		"total":       total,
		"nominal":     req.Nominal,
		"kembalian":   kembalian,
		"metode":      req.Metode,
		"referensi":   strings.TrimSpace(req.Referensi),
		"dibayarPada": now.UTC().Format(time.RFC3339),
	})
}

func (c *compatServer) heldItems(ctx context.Context, trxID int64) ([]map[string]any, error) {
	rows, err := c.db.QueryContext(ctx, `
		SELECT p.id, p.barcode, p.nama, COALESCE(pc.harga_jual, p.harga_jual), ti.qty
		FROM transaksi_item ti
		JOIN produk p ON p.id = ti.produk_id
		LEFT JOIN produk_cabang pc ON pc.produk_id = p.id AND pc.cabang_id = ti.cabang_id
		WHERE ti.transaksi_id = $1 ORDER BY ti.id`, trxID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var pid, harga int64
		var qty int
		var barcode, nama string
		if err := rows.Scan(&pid, &barcode, &nama, &harga, &qty); err != nil {
			return nil, err
		}
		items = append(items, map[string]any{"id": strconv.FormatInt(pid, 10), "barcode": barcode, "nama": nama, "harga": harga, "qty": qty})
	}
	return items, nil
}

func (c *compatServer) daftarTahan(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	rows, err := c.db.QueryContext(r.Context(), `
		SELECT t.id, COALESCE(t.kode_tahan, ''), t.dibuat_pada
		FROM transaksi t JOIN shift s ON s.id = t.shift_id
		WHERE t.kasir_id = $1 AND t.status = 'ditahan' AND s.ditutup_pada IS NULL
		ORDER BY t.id DESC`, u.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	type heldRow struct {
		id    int64
		kode  string
		waktu time.Time
	}
	var list []heldRow
	for rows.Next() {
		var h heldRow
		if err := rows.Scan(&h.id, &h.kode, &h.waktu); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		list = append(list, h)
	}
	rows.Close()
	out := make([]map[string]any, 0, len(list))
	for _, h := range list {
		items, err := c.heldItems(r.Context(), h.id)
		if err != nil || len(items) == 0 {
			continue
		}
		out = append(out, map[string]any{
			"id": strconv.FormatInt(h.id, 10), "kode": h.kode,
			"ditahanPada": h.waktu.UTC().Format(time.RFC3339), "item": items,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *compatServer) tahanTransaksi(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	var req struct {
		Item []struct {
			ProdukID string `json:"produkId"`
			Qty      int    `json:"qty"`
		} `json:"item"`
	}
	if err := decodeJSON(r, &req); err != nil || len(req.Item) == 0 {
		writeErr(w, http.StatusUnprocessableEntity, "Keranjang kosong.")
		return
	}
	tx, err := c.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback()
	var shiftID, cabID int64
	if err := tx.QueryRowContext(r.Context(), `SELECT id, cabang_id FROM shift WHERE kasir_id = $1 AND ditutup_pada IS NULL ORDER BY id DESC LIMIT 1`, u.ID).Scan(&shiftID, &cabID); err != nil {
		writeErr(w, http.StatusConflict, "Buka shift terlebih dahulu sebelum menahan transaksi.")
		return
	}
	var cnt int
	_ = tx.QueryRowContext(r.Context(), `SELECT count(*) FROM transaksi WHERE shift_id = $1 AND status = 'ditahan'`, shiftID).Scan(&cnt)
	kode := fmt.Sprintf("HOLD-%02d", cnt+1)
	var trxID int64
	var dibuat time.Time
	err = tx.QueryRowContext(r.Context(), `
		INSERT INTO transaksi (cabang_id, kode_tahan, shift_id, kasir_id, status, subtotal, diskon, total)
		VALUES ($1, $2, $3, $4, 'ditahan', 0, 0, 0) RETURNING id, dibuat_pada`, cabID, kode, shiftID, u.ID).Scan(&trxID, &dibuat)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	items := make([]map[string]any, 0, len(req.Item))
	var subtotal int64
	for _, it := range req.Item {
		pid, err := strconv.ParseInt(it.ProdukID, 10, 64)
		if err != nil || pid <= 0 || it.Qty <= 0 {
			writeErr(w, http.StatusUnprocessableEntity, "Item tidak valid.")
			return
		}
		var barcode, nama string
		var hargaJual, hargaBeli int64
		err = tx.QueryRowContext(r.Context(), `
			SELECT p.barcode, p.nama, COALESCE(pc.harga_jual, p.harga_jual), p.harga_beli
			FROM produk_cabang pc JOIN produk p ON p.id = pc.produk_id
			WHERE pc.cabang_id = $1 AND pc.produk_id = $2`, cabID, pid).Scan(&barcode, &nama, &hargaJual, &hargaBeli)
		if err != nil {
			writeErr(w, http.StatusUnprocessableEntity, "Produk tidak ditemukan.")
			return
		}
		if _, err := tx.ExecContext(r.Context(), `
			INSERT INTO transaksi_item (cabang_id, transaksi_id, produk_id, qty, harga_jual, harga_beli)
			VALUES ($1, $2, $3, $4, $5, $6)`, cabID, trxID, pid, it.Qty, hargaJual, hargaBeli); err != nil {
			writeErr(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		subtotal += int64(it.Qty) * hargaJual
		items = append(items, map[string]any{"id": strconv.FormatInt(pid, 10), "barcode": barcode, "nama": nama, "harga": hargaJual, "qty": it.Qty})
	}
	_, _ = tx.ExecContext(r.Context(), `UPDATE transaksi SET subtotal = $2, total = $2 WHERE id = $1`, trxID, subtotal)
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": strconv.FormatInt(trxID, 10), "kode": kode, "ditahanPada": dibuat.UTC().Format(time.RFC3339), "item": items})
}

func (c *compatServer) lanjutTahan(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusNotFound, "Transaksi ditahan tidak ditemukan.")
		return
	}
	tx, err := c.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback()
	var kode string
	var dibuat time.Time
	err = tx.QueryRowContext(r.Context(), `SELECT COALESCE(kode_tahan,''), dibuat_pada FROM transaksi WHERE id = $1 AND kasir_id = $2 AND status = 'ditahan' FOR UPDATE`, id, u.ID).Scan(&kode, &dibuat)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Transaksi ditahan tidak ditemukan.")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	items, err := c.heldItems(r.Context(), id)
	if err != nil || len(items) == 0 {
		writeErr(w, http.StatusConflict, "Item transaksi ditahan kosong.")
		return
	}
	_, _ = tx.ExecContext(r.Context(), `DELETE FROM transaksi_item WHERE transaksi_id = $1`, id)
	_, _ = tx.ExecContext(r.Context(), `DELETE FROM transaksi WHERE id = $1`, id)
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": strconv.FormatInt(id, 10), "kode": kode, "ditahanPada": dibuat.UTC().Format(time.RFC3339), "item": items})
}

func (c *compatServer) riwayatTransaksi(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	dari := strings.TrimSpace(r.URL.Query().Get("dari"))
	sampai := strings.TrimSpace(r.URL.Query().Get("sampai"))
	metode := strings.TrimSpace(r.URL.Query().Get("metode"))
	q := `
		SELECT t.id, t.nomor, t.dibayar_pada, p.nama_lengkap, cb.nama, pb.metode,
		       t.total, pb.nominal, pb.kembalian, COALESCE(pb.no_referensi, '')
		FROM transaksi t
		JOIN pengguna p ON p.id = t.kasir_id
		JOIN cabang cb ON cb.id = t.cabang_id
		JOIN pembayaran pb ON pb.transaksi_id = t.id
		WHERE t.status IN ('selesai', 'void', 'refund')
		  AND ($1 = 0 OR t.cabang_id = $1)
		  AND ($2 = 0 OR t.kasir_id = $2)
		  AND ($3 = '' OR pb.metode = $3)
		  AND ($4 = '' OR (t.dibayar_pada AT TIME ZONE 'Asia/Jakarta')::date >= $4::date)
		  AND ($5 = '' OR (t.dibayar_pada AT TIME ZONE 'Asia/Jakarta')::date <= $5::date)
		ORDER BY t.dibayar_pada DESC LIMIT 100`
	var filterCab, filterKasir int64
	if u.Peran == auth.PeranKasir {
		filterKasir = u.ID
	} else if u.CabangID != nil {
		filterCab = *u.CabangID
	}
	rows, err := c.db.QueryContext(r.Context(), q, filterCab, filterKasir, metode, dari, sampai)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	type trxRow struct {
		id        int64
		nomor     string
		dibayar   time.Time
		kasir     string
		cabang    string
		metode    string
		total     int64
		nominal   int64
		kembalian int64
		referensi string
	}
	var list []trxRow
	for rows.Next() {
		var x trxRow
		if err := rows.Scan(&x.id, &x.nomor, &x.dibayar, &x.kasir, &x.cabang, &x.metode, &x.total, &x.nominal, &x.kembalian, &x.referensi); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		list = append(list, x)
	}
	rows.Close()
	out := make([]map[string]any, 0, len(list))
	for _, x := range list {
		itRows, err := c.db.QueryContext(r.Context(), `
			SELECT pr.nama, ti.harga_jual, ti.qty
			FROM transaksi_item ti JOIN produk pr ON pr.id = ti.produk_id
			WHERE ti.transaksi_id = $1 ORDER BY ti.id`, x.id)
		if err != nil {
			continue
		}
		items := []map[string]any{}
		for itRows.Next() {
			var nm string
			var hg int64
			var qty int
			if itRows.Scan(&nm, &hg, &qty) == nil {
				items = append(items, map[string]any{"nama": nm, "harga": hg, "qty": qty})
			}
		}
		itRows.Close()
		if len(items) == 0 {
			continue
		}
		out = append(out, map[string]any{
			"id": strconv.FormatInt(x.id, 10), "nomor": x.nomor,
			"dibayarPada": x.dibayar.UTC().Format(time.RFC3339),
			"kasir": x.kasir, "cabang": x.cabang, "metode": x.metode,
			"total": x.total, "nominal": x.nominal, "kembalian": x.kembalian,
			"referensi": x.referensi, "item": items,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *compatServer) daftarStok(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	cabID, err := c.branchFor(r.Context(), u)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	rows, err := c.db.QueryContext(r.Context(), `
		SELECT p.id, p.barcode, p.nama, pc.stok, pc.stok_minimum
		FROM produk_cabang pc JOIN produk p ON p.id = pc.produk_id
		WHERE pc.cabang_id = $1 AND p.aktif = true ORDER BY p.nama`, cabID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id int64
		var barcode, nama string
		var stok, min int
		if err := rows.Scan(&id, &barcode, &nama, &stok, &min); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, map[string]any{"id": strconv.FormatInt(id, 10), "barcode": barcode, "nama": nama, "stok": stok, "stokMin": min})
	}
	writeJSON(w, http.StatusOK, out)
}

func mapMutasiJenis(dbJenis string) string {
	switch dbJenis {
	case "stok_masuk", "penerimaan_po":
		return "masuk"
	case "pembatalan_penjualan":
		return "void_refund"
	case "penjualan", "opname", "transfer_masuk", "transfer_keluar":
		return dbJenis
	default:
		return "masuk"
	}
}

func (c *compatServer) riwayatMutasi(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	cabID, err := c.branchFor(r.Context(), u)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	dari := strings.TrimSpace(r.URL.Query().Get("dari"))
	sampai := strings.TrimSpace(r.URL.Query().Get("sampai"))
	jenis := strings.TrimSpace(r.URL.Query().Get("jenis"))
	rows, err := c.db.QueryContext(r.Context(), `
		SELECT m.id, m.dibuat_pada, p.barcode, p.nama, m.jenis, m.qty, m.stok_setelah, COALESCE(m.catatan,''), u.nama_lengkap
		FROM mutasi_stok m
		JOIN produk p ON p.id = m.produk_id
		JOIN pengguna u ON u.id = m.dibuat_oleh
		WHERE m.cabang_id = $1
		  AND ($2 = '' OR (m.dibuat_pada AT TIME ZONE 'Asia/Jakarta')::date >= $2::date)
		  AND ($3 = '' OR (m.dibuat_pada AT TIME ZONE 'Asia/Jakarta')::date <= $3::date)
		ORDER BY m.id DESC LIMIT 200`, cabID, dari, sampai)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id int64
		var waktu time.Time
		var barcode, nama, j, ket, oleh string
		var qty, setelah int
		if err := rows.Scan(&id, &waktu, &barcode, &nama, &j, &qty, &setelah, &ket, &oleh); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		mj := mapMutasiJenis(j)
		if jenis != "" && mj != jenis {
			continue
		}
		out = append(out, map[string]any{
			"id": strconv.FormatInt(id, 10), "waktu": waktu.UTC().Format(time.RFC3339),
			"barcode": barcode, "nama": nama, "jenis": mj,
			"jumlah": qty, "stokSetelah": setelah, "keterangan": ket, "oleh": oleh,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *compatServer) stokMinimum(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	var filterCab int64
	if u.Peran != auth.PeranOwner && u.CabangID != nil {
		filterCab = *u.CabangID
	}
	rows, err := c.db.QueryContext(r.Context(), `
		SELECT pc.produk_id, cb.nama, p.nama, pc.stok, pc.stok_minimum
		FROM produk_cabang pc
		JOIN cabang cb ON cb.id = pc.cabang_id
		JOIN produk p ON p.id = pc.produk_id
		WHERE p.aktif = true AND pc.stok < pc.stok_minimum
		  AND ($1 = 0 OR pc.cabang_id = $1)
		ORDER BY cb.id, p.nama`, filterCab)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var pid int64
		var cab, nama string
		var stok, min int
		if err := rows.Scan(&pid, &cab, &nama, &stok, &min); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, map[string]any{"id": strconv.FormatInt(pid, 10), "cabang": cab, "nama": nama, "stok": stok, "stokMin": min})
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *compatServer) stokMasuk(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	var req struct {
		Kunci      string `json:"kunci"`
		ProdukID   string `json:"produkId"`
		Jumlah     int    `json:"jumlah"`
		Keterangan string `json:"keterangan"`
	}
	if err := decodeJSON(r, &req); err != nil || req.Jumlah <= 0 {
		writeErr(w, http.StatusUnprocessableEntity, "Isian stok masuk tidak valid.")
		return
	}
	fullKey, hit := c.checkIdem(w, "stok_masuk", u, req.Kunci)
	if hit {
		return
	}
	pid, err := strconv.ParseInt(req.ProdukID, 10, 64)
	if err != nil || pid <= 0 {
		writeErr(w, http.StatusUnprocessableEntity, "Produk tidak valid.")
		return
	}
	cabID, err := c.branchFor(r.Context(), u)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	tx, err := c.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback()
	var stok int
	var nama string
	err = tx.QueryRowContext(r.Context(), `
		SELECT pc.stok, p.nama FROM produk_cabang pc JOIN produk p ON p.id = pc.produk_id
		WHERE pc.cabang_id = $1 AND pc.produk_id = $2 FOR UPDATE`, cabID, pid).Scan(&stok, &nama)
	if err != nil {
		writeErr(w, http.StatusNotFound, "Produk tidak ditemukan di cabang ini.")
		return
	}
	baru := stok + req.Jumlah
	_, _ = tx.ExecContext(r.Context(), `UPDATE produk_cabang SET stok = $3 WHERE cabang_id = $1 AND produk_id = $2`, cabID, pid, baru)
	var mutID int64
	if err := tx.QueryRowContext(r.Context(), `
		INSERT INTO mutasi_stok (cabang_id, produk_id, jenis, qty, stok_setelah, catatan, dibuat_oleh)
		VALUES ($1, $2, 'stok_masuk', $3, $4, $5, $6) RETURNING id`,
		cabID, pid, req.Jumlah, baru, strings.TrimSpace(req.Keterangan), u.ID).Scan(&mutID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	c.saveAndWrite(w, fullKey, http.StatusCreated, map[string]any{"id": strconv.FormatInt(mutID, 10), "nama": nama, "jumlah": req.Jumlah, "stokSetelah": baru})
}

func (c *compatServer) stokOpname(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	var req struct {
		Kunci   string `json:"kunci"`
		Catatan string `json:"catatan"`
		Item    []struct {
			ProdukID  string `json:"produkId"`
			StokFisik int    `json:"stokFisik"`
		} `json:"item"`
	}
	if err := decodeJSON(r, &req); err != nil || len(req.Item) == 0 {
		writeErr(w, http.StatusUnprocessableEntity, "Isi stok fisik minimal satu barang.")
		return
	}
	fullKey, hit := c.checkIdem(w, "opname", u, req.Kunci)
	if hit {
		return
	}
	cabID, err := c.branchFor(r.Context(), u)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	tx, err := c.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback()
	now := time.Now()
	nomor, err := nextNomor(r.Context(), tx, cabID, "opname", now)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var opnID int64
	err = tx.QueryRowContext(r.Context(), `
		INSERT INTO stok_opname (nomor, cabang_id, tanggal, dibuat_oleh, catatan)
		VALUES ($1, $2, $3::date, $4, $5) RETURNING id`,
		nomor, cabID, now.In(wibZone).Format("2006-01-02"), u.ID, strings.TrimSpace(req.Catatan)).Scan(&opnID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	outItems := make([]map[string]any, 0, len(req.Item))
	for _, it := range req.Item {
		pid, err := strconv.ParseInt(it.ProdukID, 10, 64)
		if err != nil || pid <= 0 || it.StokFisik < 0 {
			writeErr(w, http.StatusUnprocessableEntity, "Data item opname tidak valid.")
			return
		}
		var stokSistem int
		var barcode, nama string
		err = tx.QueryRowContext(r.Context(), `
			SELECT pc.stok, p.barcode, p.nama FROM produk_cabang pc JOIN produk p ON p.id = pc.produk_id
			WHERE pc.cabang_id = $1 AND pc.produk_id = $2 FOR UPDATE`, cabID, pid).Scan(&stokSistem, &barcode, &nama)
		if err != nil {
			writeErr(w, http.StatusNotFound, "Produk tidak ditemukan di cabang ini.")
			return
		}
		selisih := it.StokFisik - stokSistem
		_, _ = tx.ExecContext(r.Context(), `INSERT INTO stok_opname_item (opname_id, produk_id, stok_sistem, stok_fisik) VALUES ($1, $2, $3, $4)`, opnID, pid, stokSistem, it.StokFisik)
		_, _ = tx.ExecContext(r.Context(), `UPDATE produk_cabang SET stok = $3 WHERE cabang_id = $1 AND produk_id = $2`, cabID, pid, it.StokFisik)
		if selisih != 0 {
			if _, err := tx.ExecContext(r.Context(), `
				INSERT INTO mutasi_stok (cabang_id, produk_id, jenis, qty, stok_setelah, opname_id, catatan, dibuat_oleh)
				VALUES ($1, $2, 'opname', $3, $4, $5, $6, $7)`,
				cabID, pid, selisih, it.StokFisik, opnID, nomor, u.ID); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		outItems = append(outItems, map[string]any{
			"produkId": strconv.FormatInt(pid, 10), "barcode": barcode, "nama": nama,
			"stokSistem": stokSistem, "stokFisik": it.StokFisik, "selisih": selisih,
		})
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	c.saveAndWrite(w, fullKey, http.StatusCreated, map[string]any{
		"id": strconv.FormatInt(opnID, 10), "waktu": now.UTC().Format(time.RFC3339), "item": outItems,
	})
}

func (c *compatServer) transferTujuan(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	cabID, err := c.branchFor(r.Context(), u)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	rows, err := c.db.QueryContext(r.Context(), `SELECT id, nama FROM cabang WHERE aktif = true AND id <> $1 ORDER BY nama`, cabID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id int64
		var nama string
		if rows.Scan(&id, &nama) == nil {
			out = append(out, map[string]any{"id": strconv.FormatInt(id, 10), "nama": nama})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *compatServer) transferRow(ctx context.Context, tid, myCabID int64) (map[string]any, error) {
	var id, dariID, keID int64
	var nomor, dariNama, keNama, status, barcode, nama string
	var qty int
	var dikirim time.Time
	var diterima sql.NullTime
	err := c.db.QueryRowContext(ctx, `
		SELECT tr.id, tr.nomor, tr.dari_cabang_id, cd.nama, tr.ke_cabang_id, ck.nama, tr.status,
		       tr.dikirim_pada, tr.diterima_pada, p.barcode, p.nama, ti.qty_kirim
		FROM transfer_stok tr
		JOIN cabang cd ON cd.id = tr.dari_cabang_id
		JOIN cabang ck ON ck.id = tr.ke_cabang_id
		JOIN transfer_stok_item ti ON ti.transfer_id = tr.id
		JOIN produk p ON p.id = ti.produk_id
		WHERE tr.id = $1 LIMIT 1`, tid).Scan(&id, &nomor, &dariID, &dariNama, &keID, &keNama, &status, &dikirim, &diterima, &barcode, &nama, &qty)
	if err != nil {
		return nil, err
	}
	arah, lawan := "keluar", keNama
	if keID == myCabID {
		arah, lawan = "masuk", dariNama
	}
	var terima any
	if diterima.Valid {
		terima = diterima.Time.UTC().Format(time.RFC3339)
	}
	return map[string]any{
		"id": strconv.FormatInt(id, 10), "nomor": nomor, "arah": arah, "cabangLawan": lawan,
		"barcode": barcode, "nama": nama, "jumlah": qty, "status": status,
		"waktuKirim": dikirim.UTC().Format(time.RFC3339), "waktuTerima": terima,
	}, nil
}

func (c *compatServer) daftarTransfer(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	cabID, err := c.branchFor(r.Context(), u)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	rows, err := c.db.QueryContext(r.Context(), `SELECT id FROM transfer_stok WHERE (dari_cabang_id = $1 OR ke_cabang_id = $1) AND status IN ('dikirim','diterima') ORDER BY id DESC`, cabID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		if m, err := c.transferRow(r.Context(), id, cabID); err == nil {
			out = append(out, m)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *compatServer) kirimTransfer(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	var req struct {
		Kunci    string `json:"kunci"`
		TujuanID string `json:"tujuanId"`
		ProdukID string `json:"produkId"`
		Jumlah   int    `json:"jumlah"`
	}
	if err := decodeJSON(r, &req); err != nil || req.Jumlah <= 0 {
		writeErr(w, http.StatusUnprocessableEntity, "Isian transfer tidak valid.")
		return
	}
	fullKey, hit := c.checkIdem(w, "transfer_kirim", u, req.Kunci)
	if hit {
		return
	}
	cabID, err := c.branchFor(r.Context(), u)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	tujuanID, err1 := strconv.ParseInt(req.TujuanID, 10, 64)
	prodID, err2 := strconv.ParseInt(req.ProdukID, 10, 64)
	if err1 != nil || err2 != nil || tujuanID <= 0 || prodID <= 0 || tujuanID == cabID {
		writeErr(w, http.StatusUnprocessableEntity, "Cabang tujuan atau produk tidak valid.")
		return
	}
	tx, err := c.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback()
	var stok int
	if err := tx.QueryRowContext(r.Context(), `SELECT stok FROM produk_cabang WHERE cabang_id = $1 AND produk_id = $2 FOR UPDATE`, cabID, prodID).Scan(&stok); err != nil {
		writeErr(w, http.StatusNotFound, "Produk tidak ditemukan di cabang ini.")
		return
	}
	if stok < req.Jumlah {
		writeErr(w, http.StatusConflict, "Stok cabang asal tidak cukup.")
		return
	}
	now := time.Now()
	nomor, err := nextNomor(r.Context(), tx, cabID, "transfer", now)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var trID int64
	err = tx.QueryRowContext(r.Context(), `INSERT INTO transfer_stok (nomor, dari_cabang_id, ke_cabang_id, dikirim_oleh) VALUES ($1, $2, $3, $4) RETURNING id`, nomor, cabID, tujuanID, u.ID).Scan(&trID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	_, _ = tx.ExecContext(r.Context(), `INSERT INTO transfer_stok_item (transfer_id, produk_id, qty_kirim) VALUES ($1, $2, $3)`, trID, prodID, req.Jumlah)
	baru := stok - req.Jumlah
	_, _ = tx.ExecContext(r.Context(), `UPDATE produk_cabang SET stok = $3 WHERE cabang_id = $1 AND produk_id = $2`, cabID, prodID, baru)
	if _, err := tx.ExecContext(r.Context(), `
		INSERT INTO mutasi_stok (cabang_id, produk_id, jenis, qty, stok_setelah, transfer_keluar_id, catatan, dibuat_oleh)
		VALUES ($1, $2, 'transfer_keluar', $3, $4, $5, $6, $7)`, cabID, prodID, -req.Jumlah, baru, trID, nomor, u.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	row, err := c.transferRow(r.Context(), trID, cabID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	c.saveAndWrite(w, fullKey, http.StatusCreated, row)
}

func (c *compatServer) terimaTransfer(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusNotFound, "Transfer tidak ditemukan.")
		return
	}
	cabID, err := c.branchFor(r.Context(), u)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	tx, err := c.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback()
	var nomor, status string
	var prodID int64
	var qty int
	err = tx.QueryRowContext(r.Context(), `
		SELECT tr.nomor, tr.status, ti.produk_id, ti.qty_kirim
		FROM transfer_stok tr JOIN transfer_stok_item ti ON ti.transfer_id = tr.id
		WHERE tr.id = $1 AND tr.ke_cabang_id = $2 FOR UPDATE`, id, cabID).Scan(&nomor, &status, &prodID, &qty)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Transfer tidak ditemukan.")
		return
	}
	if status != "dikirim" {
		writeErr(w, http.StatusConflict, "Transfer sudah diterima atau dibatalkan.")
		return
	}
	_, _ = tx.ExecContext(r.Context(), `INSERT INTO produk_cabang (cabang_id, produk_id, stok, stok_minimum) VALUES ($1, $2, 0, 5) ON CONFLICT DO NOTHING`, cabID, prodID)
	var stok int
	_ = tx.QueryRowContext(r.Context(), `SELECT stok FROM produk_cabang WHERE cabang_id = $1 AND produk_id = $2 FOR UPDATE`, cabID, prodID).Scan(&stok)
	baru := stok + qty
	_, _ = tx.ExecContext(r.Context(), `UPDATE produk_cabang SET stok = $3 WHERE cabang_id = $1 AND produk_id = $2`, cabID, prodID, baru)
	_, _ = tx.ExecContext(r.Context(), `UPDATE transfer_stok_item SET qty_terima = $2 WHERE transfer_id = $1`, id, qty)
	_, _ = tx.ExecContext(r.Context(), `UPDATE transfer_stok SET status = 'diterima', diterima_oleh = $2, diterima_pada = now() WHERE id = $1`, id, u.ID)
	if _, err := tx.ExecContext(r.Context(), `
		INSERT INTO mutasi_stok (cabang_id, produk_id, jenis, qty, stok_setelah, transfer_masuk_id, catatan, dibuat_oleh)
		VALUES ($1, $2, 'transfer_masuk', $3, $4, $5, $6, $7)`, cabID, prodID, qty, baru, id, nomor, u.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	row, err := c.transferRow(r.Context(), id, cabID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, row)
}

func (c *compatServer) daftarVoidRefund(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	if status == "" {
		status = "menunggu"
	}
	var filterCab int64
	if u.CabangID != nil {
		filterCab = *u.CabangID
	}
	rows, err := c.db.QueryContext(r.Context(), `
		SELECT pp.id, t.nomor, pp.jenis, pp.nominal, p.nama_lengkap, pp.alasan
		FROM permintaan_pembatalan pp
		JOIN transaksi t ON t.id = pp.transaksi_id
		JOIN pengguna p ON p.id = pp.diminta_oleh
		WHERE pp.status = $1 AND ($2 = 0 OR t.cabang_id = $2)
		ORDER BY pp.id DESC`, status, filterCab)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, nom int64
		var nomor, jenis, kasir, alasan string
		if rows.Scan(&id, &nomor, &jenis, &nom, &kasir, &alasan) == nil {
			out = append(out, map[string]any{"id": strconv.FormatInt(id, 10), "nomor": nomor, "jenis": jenis, "nominal": nom, "kasir": kasir, "alasan": alasan})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *compatServer) putuskanVoidRefund(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	aksi := r.PathValue("aksi")
	if err != nil || id <= 0 || (aksi != "setujui" && aksi != "tolak") {
		writeErr(w, http.StatusNotFound, "Permintaan tidak ditemukan.")
		return
	}
	var req struct {
		Username string `json:"username"`
		Pin      string `json:"pin"`
		Catatan  string `json:"catatan"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "permintaan tidak valid")
		return
	}
	sup, err := c.l.VerifikasiSupervisor(r.Context(), u, strings.TrimSpace(req.Username), req.Pin)
	if err != nil {
		writeErr(w, http.StatusForbidden, "Akun atau PIN supervisor salah / tidak berhak.")
		return
	}
	newStatus := "ditolak"
	if aksi == "setujui" {
		newStatus = "disetujui"
	}
	tx, err := c.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback()
	var tid, cabID int64
	var jenis, nomor string
	err = tx.QueryRowContext(r.Context(), `
		SELECT pp.transaksi_id, t.cabang_id, pp.jenis, t.nomor
		FROM permintaan_pembatalan pp JOIN transaksi t ON t.id = pp.transaksi_id
		WHERE pp.id = $1 AND pp.status = 'menunggu' FOR UPDATE`, id).Scan(&tid, &cabID, &jenis, &nomor)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusConflict, "Permintaan tidak ada atau sudah diputuskan.")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `
		UPDATE permintaan_pembatalan
		SET status = $2, diputuskan_oleh = $3, diputuskan_pada = now(), catatan_keputusan = $4
		WHERE id = $1`, id, newStatus, sup.ID, strings.TrimSpace(req.Catatan)); err != nil {
		writeErr(w, http.StatusConflict, "Pemutus tidak boleh sama dengan pengaju.")
		return
	}
	if aksi == "setujui" {
		_, _ = tx.ExecContext(r.Context(), `UPDATE transaksi SET status = $2 WHERE id = $1`, tid, jenis)
		itRows, err := tx.QueryContext(r.Context(), `SELECT produk_id, qty FROM transaksi_item WHERE transaksi_id = $1`, tid)
		if err == nil {
			type it struct {
				pid int64
				qty int
			}
			var list []it
			for itRows.Next() {
				var x it
				if itRows.Scan(&x.pid, &x.qty) == nil {
					list = append(list, x)
				}
			}
			itRows.Close()
			for _, x := range list {
				var stok int
				_ = tx.QueryRowContext(r.Context(), `SELECT stok FROM produk_cabang WHERE cabang_id = $1 AND produk_id = $2 FOR UPDATE`, cabID, x.pid).Scan(&stok)
				baru := stok + x.qty
				_, _ = tx.ExecContext(r.Context(), `UPDATE produk_cabang SET stok = $3 WHERE cabang_id = $1 AND produk_id = $2`, cabID, x.pid, baru)
				_, _ = tx.ExecContext(r.Context(), `
					INSERT INTO mutasi_stok (cabang_id, produk_id, jenis, qty, stok_setelah, transaksi_id, catatan, dibuat_oleh)
					VALUES ($1, $2, 'pembatalan_penjualan', $3, $4, $5, $6, $7)`, cabID, x.pid, x.qty, baru, tid, nomor, sup.ID)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": strconv.FormatInt(id, 10), "status": newStatus})
}

func (c *compatServer) daftarSupplier(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	rows, err := c.db.QueryContext(r.Context(), `SELECT id, nama, COALESCE(telepon,''), COALESCE(alamat,''), aktif FROM supplier ORDER BY id`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id int64
		var nama, telp, alamat string
		var aktif bool
		if rows.Scan(&id, &nama, &telp, &alamat, &aktif) == nil {
			out = append(out, map[string]any{"id": strconv.FormatInt(id, 10), "nama": nama, "kontak": telp, "alamat": alamat, "aktif": aktif})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *compatServer) buatSupplier(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	var req struct {
		Kunci  string `json:"kunci"`
		Nama   string `json:"nama"`
		Kontak string `json:"kontak"`
		Alamat string `json:"alamat"`
	}
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.Nama) == "" {
		writeErr(w, http.StatusUnprocessableEntity, "Nama supplier wajib diisi.")
		return
	}
	fullKey, hit := c.checkIdem(w, "supplier", u, req.Kunci)
	if hit {
		return
	}
	nama := strings.TrimSpace(req.Nama)
	var dup int
	_ = c.db.QueryRowContext(r.Context(), `SELECT count(*) FROM supplier WHERE lower(nama) = lower($1)`, nama).Scan(&dup)
	if dup > 0 {
		writeErr(w, http.StatusConflict, "Supplier sudah ada.")
		return
	}
	var id int64
	if err := c.db.QueryRowContext(r.Context(), `INSERT INTO supplier (nama, telepon, alamat) VALUES ($1, $2, $3) RETURNING id`, nama, strings.TrimSpace(req.Kontak), strings.TrimSpace(req.Alamat)).Scan(&id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	c.saveAndWrite(w, fullKey, http.StatusCreated, map[string]any{"id": strconv.FormatInt(id, 10), "nama": nama, "kontak": strings.TrimSpace(req.Kontak), "alamat": strings.TrimSpace(req.Alamat), "aktif": true})
}

func (c *compatServer) daftarBarangPO(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	rows, err := c.db.QueryContext(r.Context(), `SELECT id, barcode, nama, harga_beli FROM produk WHERE aktif = true ORDER BY nama`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, beli int64
		var barcode, nama string
		if rows.Scan(&id, &barcode, &nama, &beli) == nil {
			out = append(out, map[string]any{"id": strconv.FormatInt(id, 10), "barcode": barcode, "nama": nama, "hargaBeli": beli})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *compatServer) poView(ctx context.Context, poID int64) (map[string]any, error) {
	var id, total int64
	var nomor, supplier, tanggal, status string
	err := c.db.QueryRowContext(ctx, `
		SELECT po.id, po.nomor, s.nama, to_char(po.tanggal, 'YYYY-MM-DD'),
		       CASE WHEN po.status IN ('menunggu','diterima') THEN po.status ELSE 'menunggu' END,
		       po.total
		FROM purchase_order po JOIN supplier s ON s.id = po.supplier_id
		WHERE po.id = $1`, poID).Scan(&id, &nomor, &supplier, &tanggal, &status, &total)
	if err != nil {
		return nil, err
	}
	rows, err := c.db.QueryContext(ctx, `
		SELECT pi.produk_id, p.nama, pi.qty, pi.harga_beli
		FROM po_item pi JOIN produk p ON p.id = pi.produk_id
		WHERE pi.po_id = $1 ORDER BY pi.id`, poID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []map[string]any{}
	var sumTotal int64
	for rows.Next() {
		var pid, hb int64
		var nama string
		var qty int
		if rows.Scan(&pid, &nama, &qty, &hb) == nil {
			sumTotal += int64(qty) * hb
			items = append(items, map[string]any{"produkId": strconv.FormatInt(pid, 10), "nama": nama, "jumlah": qty, "hargaBeli": hb})
		}
	}
	return map[string]any{
		"id": strconv.FormatInt(id, 10), "nomor": nomor, "supplier": supplier,
		"tanggal": tanggal, "status": status, "total": sumTotal, "item": items,
	}, nil
}

func (c *compatServer) daftarPO(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	var filterCab int64
	if u.CabangID != nil {
		filterCab = *u.CabangID
	}
	rows, err := c.db.QueryContext(r.Context(), `SELECT id FROM purchase_order WHERE status IN ('menunggu','diterima') AND ($1 = 0 OR cabang_id = $1) ORDER BY id DESC`, filterCab)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		if v, err := c.poView(r.Context(), id); err == nil {
			out = append(out, v)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *compatServer) buatPO(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	var req struct {
		Kunci      string `json:"kunci"`
		SupplierID string `json:"supplierId"`
		Tanggal    string `json:"tanggal"`
		Item       []struct {
			ProdukID  string `json:"produkId"`
			Jumlah    int    `json:"jumlah"`
			HargaBeli int64  `json:"hargaBeli"`
		} `json:"item"`
	}
	if err := decodeJSON(r, &req); err != nil || len(req.Item) == 0 {
		writeErr(w, http.StatusUnprocessableEntity, "Data PO tidak valid.")
		return
	}
	fullKey, hit := c.checkIdem(w, "buat_po", u, req.Kunci)
	if hit {
		return
	}
	supID, err := strconv.ParseInt(req.SupplierID, 10, 64)
	if err != nil || supID <= 0 {
		writeErr(w, http.StatusUnprocessableEntity, "Supplier tidak valid.")
		return
	}
	cabID, err := c.branchFor(r.Context(), u)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	tx, err := c.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback()
	now := time.Now()
	nomor, err := nextNomor(r.Context(), tx, cabID, "po", now)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var total int64
	for _, it := range req.Item {
		if it.Jumlah <= 0 || it.HargaBeli < 0 {
			writeErr(w, http.StatusUnprocessableEntity, "Item PO tidak valid.")
			return
		}
		total += int64(it.Jumlah) * it.HargaBeli
	}
	var poID int64
	err = tx.QueryRowContext(r.Context(), `
		INSERT INTO purchase_order (cabang_id, nomor, supplier_id, tanggal, total, dibuat_oleh)
		VALUES ($1, $2, $3, $4::date, $5, $6) RETURNING id`, cabID, nomor, supID, req.Tanggal, total, u.ID).Scan(&poID)
	if err != nil {
		writeErr(w, http.StatusConflict, "Supplier atau tanggal PO tidak valid.")
		return
	}
	for _, it := range req.Item {
		pid, _ := strconv.ParseInt(it.ProdukID, 10, 64)
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO po_item (po_id, produk_id, qty, harga_beli) VALUES ($1, $2, $3, $4)`, poID, pid, it.Jumlah, it.HargaBeli); err != nil {
			writeErr(w, http.StatusConflict, "Produk PO tidak valid.")
			return
		}
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	v, err := c.poView(r.Context(), poID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	c.saveAndWrite(w, fullKey, http.StatusCreated, v)
}

func (c *compatServer) terimaPO(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	poID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || poID <= 0 {
		writeErr(w, http.StatusNotFound, "PO tidak ditemukan.")
		return
	}
	tx, err := c.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback()
	var cabID int64
	var nomor, status string
	err = tx.QueryRowContext(r.Context(), `SELECT cabang_id, nomor, status FROM purchase_order WHERE id = $1 FOR UPDATE`, poID).Scan(&cabID, &nomor, &status)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "PO tidak ditemukan.")
		return
	}
	if status != "menunggu" {
		writeErr(w, http.StatusConflict, "PO sudah diterima.")
		return
	}
	var penID int64
	if err := tx.QueryRowContext(r.Context(), `INSERT INTO penerimaan_barang (po_id, cabang_id, diterima_oleh) VALUES ($1, $2, $3) RETURNING id`, poID, cabID, u.ID).Scan(&penID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	rows, err := tx.QueryContext(r.Context(), `SELECT id, produk_id, qty, harga_beli FROM po_item WHERE po_id = $1`, poID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	type poLine struct {
		id, pid, hb int64
		qty         int
	}
	var items []poLine
	for rows.Next() {
		var x poLine
		if rows.Scan(&x.id, &x.pid, &x.qty, &x.hb) == nil {
			items = append(items, x)
		}
	}
	rows.Close()
	for _, x := range items {
		_, _ = tx.ExecContext(r.Context(), `INSERT INTO penerimaan_item (penerimaan_id, po_id, po_item_id, produk_id, qty, harga_beli) VALUES ($1, $2, $3, $4, $5, $6)`, penID, poID, x.id, x.pid, x.qty, x.hb)
		_, _ = tx.ExecContext(r.Context(), `UPDATE po_item SET qty_diterima = $2 WHERE id = $1`, x.id, x.qty)
		_, _ = tx.ExecContext(r.Context(), `UPDATE produk SET harga_beli = $2, diubah_pada = now() WHERE id = $1`, x.pid, x.hb)
		_, _ = tx.ExecContext(r.Context(), `INSERT INTO produk_cabang (cabang_id, produk_id, stok, stok_minimum) VALUES ($1, $2, 0, 5) ON CONFLICT DO NOTHING`, cabID, x.pid)
		var stok int
		_ = tx.QueryRowContext(r.Context(), `SELECT stok FROM produk_cabang WHERE cabang_id = $1 AND produk_id = $2 FOR UPDATE`, cabID, x.pid).Scan(&stok)
		baru := stok + x.qty
		_, _ = tx.ExecContext(r.Context(), `UPDATE produk_cabang SET stok = $3 WHERE cabang_id = $1 AND produk_id = $2`, cabID, x.pid, baru)
		_, _ = tx.ExecContext(r.Context(), `INSERT INTO mutasi_stok (cabang_id, produk_id, jenis, qty, stok_setelah, penerimaan_id, catatan, dibuat_oleh) VALUES ($1, $2, 'penerimaan_po', $3, $4, $5, $6, $7)`,
			cabID, x.pid, x.qty, baru, penID, nomor, u.ID)
	}
	_, _ = tx.ExecContext(r.Context(), `UPDATE purchase_order SET status = 'diterima' WHERE id = $1`, poID)
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	v, err := c.poView(r.Context(), poID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (c *compatServer) daftarPromo(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	rows, err := c.db.QueryContext(r.Context(), `
		SELECT pr.id, pr.produk_id, p.nama, pr.tipe, pr.nilai, to_char(pr.mulai, 'YYYY-MM-DD'), to_char(pr.selesai, 'YYYY-MM-DD'), pr.aktif
		FROM promo pr JOIN produk p ON p.id = pr.produk_id ORDER BY pr.id DESC`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, pid, nilai int64
		var pnama, jenis, mulai, selesai string
		var aktif bool
		if rows.Scan(&id, &pid, &pnama, &jenis, &nilai, &mulai, &selesai, &aktif) == nil {
			out = append(out, map[string]any{
				"id": strconv.FormatInt(id, 10), "produkId": strconv.FormatInt(pid, 10),
				"produk": pnama, "jenis": jenis, "nilai": nilai, "mulai": mulai, "selesai": selesai, "aktif": aktif,
			})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (c *compatServer) buatPromo(w http.ResponseWriter, r *http.Request, u *auth.Pengguna) {
	var req struct {
		Kunci    string `json:"kunci"`
		ProdukID string `json:"produkId"`
		Jenis    string `json:"jenis"`
		Nilai    int64  `json:"nilai"`
		Mulai    string `json:"mulai"`
		Selesai  string `json:"selesai"`
	}
	if err := decodeJSON(r, &req); err != nil || req.Nilai <= 0 {
		writeErr(w, http.StatusUnprocessableEntity, "Data promo tidak valid.")
		return
	}
	fullKey, hit := c.checkIdem(w, "buat_promo", u, req.Kunci)
	if hit {
		return
	}
	pid, err := strconv.ParseInt(req.ProdukID, 10, 64)
	if err != nil || pid <= 0 {
		writeErr(w, http.StatusUnprocessableEntity, "Produk promo tidak valid.")
		return
	}
	var pnama string
	if err := c.db.QueryRowContext(r.Context(), `SELECT nama FROM produk WHERE id = $1`, pid).Scan(&pnama); err != nil {
		writeErr(w, http.StatusNotFound, "Produk tidak ditemukan.")
		return
	}
	var id int64
	err = c.db.QueryRowContext(r.Context(), `
		INSERT INTO promo (nama, produk_id, tipe, nilai, mulai, selesai)
		VALUES ($1, $2, $3, $4, $5::date, $6::date) RETURNING id`,
		"Promo "+pnama, pid, req.Jenis, req.Nilai, req.Mulai, req.Selesai).Scan(&id)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, "Periode atau nilai promo tidak valid.")
		return
	}
	c.saveAndWrite(w, fullKey, http.StatusCreated, map[string]any{
		"id": strconv.FormatInt(id, 10), "produkId": strconv.FormatInt(pid, 10),
		"produk": pnama, "jenis": req.Jenis, "nilai": req.Nilai, "mulai": req.Mulai, "selesai": req.Selesai, "aktif": true,
	})
}

func (c *compatServer) ubahPromo(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusNotFound, "Promo tidak ditemukan.")
		return
	}
	var req struct {
		Aktif *bool `json:"aktif"`
	}
	if err := decodeJSON(r, &req); err != nil || req.Aktif == nil {
		writeErr(w, http.StatusBadRequest, "permintaan tidak valid")
		return
	}
	var pid, nilai int64
	var pnama, jenis, mulai, selesai string
	var aktif bool
	err = c.db.QueryRowContext(r.Context(), `
		UPDATE promo pr SET aktif = $2 FROM produk p
		WHERE pr.id = $1 AND p.id = pr.produk_id
		RETURNING pr.produk_id, p.nama, pr.tipe, pr.nilai, to_char(pr.mulai,'YYYY-MM-DD'), to_char(pr.selesai,'YYYY-MM-DD'), pr.aktif`,
		id, *req.Aktif).Scan(&pid, &pnama, &jenis, &nilai, &mulai, &selesai, &aktif)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "Promo tidak ditemukan.")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": strconv.FormatInt(id, 10), "produkId": strconv.FormatInt(pid, 10),
		"produk": pnama, "jenis": jenis, "nilai": nilai, "mulai": mulai, "selesai": selesai, "aktif": aktif,
	})
}

func (c *compatServer) dashboard(w http.ResponseWriter, r *http.Request, _ *auth.Pengguna) {
	dari := strings.TrimSpace(r.URL.Query().Get("dari"))
	sampai := strings.TrimSpace(r.URL.Query().Get("sampai"))
	cabFilter := strings.TrimSpace(r.URL.Query().Get("cabang"))
	var cabID int64
	if cabFilter != "" {
		cabID, _ = strconv.ParseInt(cabFilter, 10, 64)
	}
	rows, err := c.db.QueryContext(r.Context(), `
		WITH trx AS (
			SELECT t.id, t.cabang_id, t.total,
			       COALESCE((SELECT SUM(ti.qty * ti.harga_beli) FROM transaksi_item ti WHERE ti.transaksi_id = t.id), 0) AS hpp
			FROM transaksi t
			WHERE t.status = 'selesai'
			  AND ($2 = '' OR (t.dibayar_pada AT TIME ZONE 'Asia/Jakarta')::date >= $2::date)
			  AND ($3 = '' OR (t.dibayar_pada AT TIME ZONE 'Asia/Jakarta')::date <= $3::date)
		)
		SELECT c.id, c.nama,
		       COALESCE(SUM(trx.total), 0)::bigint,
		       COALESCE(SUM(trx.hpp), 0)::bigint,
		       COUNT(trx.id)::bigint
		FROM cabang c
		LEFT JOIN trx ON trx.cabang_id = c.id
		WHERE ($1 = 0 OR c.id = $1)
		GROUP BY c.id, c.nama
		ORDER BY c.id`, cabID, dari, sampai)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	cabList := []map[string]any{}
	var totOmzet, totHpp, totTrx int64
	for rows.Next() {
		var id, omz, hpp, trxCnt int64
		var nama string
		if rows.Scan(&id, &nama, &omz, &hpp, &trxCnt) == nil {
			totOmzet += omz
			totHpp += hpp
			totTrx += trxCnt
			cabList = append(cabList, map[string]any{
				"id": strconv.FormatInt(id, 10), "nama": nama,
				"omzet": omz, "hpp": hpp, "labaKotor": omz - hpp, "transaksi": trxCnt,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ringkasan": map[string]any{
			"omzet": totOmzet, "hpp": totHpp, "labaKotor": totOmzet - totHpp, "transaksi": totTrx,
		},
		"cabang": cabList,
	})
}

func strVal(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
