package backup

import (
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// envLibpq memetakan kata kunci koneksi libpq ke variabel environment-nya.
var envLibpq = map[string]string{
	"host":                 "PGHOST",
	"hostaddr":             "PGHOSTADDR",
	"port":                 "PGPORT",
	"dbname":               "PGDATABASE",
	"user":                 "PGUSER",
	"password":             "PGPASSWORD",
	"passfile":             "PGPASSFILE",
	"connect_timeout":      "PGCONNECT_TIMEOUT",
	"application_name":     "PGAPPNAME",
	"sslmode":              "PGSSLMODE",
	"sslrootcert":          "PGSSLROOTCERT",
	"sslcert":              "PGSSLCERT",
	"sslkey":               "PGSSLKEY",
	"sslcrl":               "PGSSLCRL",
	"sslsni":               "PGSSLSNI",
	"sslcompression":       "PGSSLCOMPRESSION",
	"channel_binding":      "PGCHANNELBINDING",
	"target_session_attrs": "PGTARGETSESSIONATTRS",
	"options":              "PGOPTIONS",
	"service":              "PGSERVICE",
	"krbsrvname":           "PGKRBSRVNAME",
	"gssencmode":           "PGGSSENCMODE",
	"requirepeer":          "PGREQUIREPEER",
}

// errDSN sengaja generik: galat url.Parse memuat DSN utuh (termasuk kata sandi).
var errDSN = errors.New("DATABASE_URL tidak bisa diterjemahkan untuk pg_dump")

// envDariDSN menguraikan DSN (URL postgres:// atau key=value) menjadi daftar "PGxxx=nilai" untuk
// proses pg_dump, termasuk sslmode dan sertifikat sehingga TLS yang dipakai aplikasi ikut dipakai dump.
// Parameter yang tidak punya padanan libpq (mis. pool_max_conns, default_query_exec_mode, statement_cache_capacity
// milik pgx, atau parameter runtime seperti search_path) tidak diteruskan; namanya dikembalikan terurut di
// diabaikan agar bisa dicatat. Galat tidak pernah memuat nilai DSN, hanya nama kata kuncinya.
func envDariDSN(dsn string) (env, diabaikan []string, err error) {
	var kv map[string]string
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		kv, err = uraiURL(dsn)
	} else {
		kv, err = uraiKeyValue(dsn)
	}
	if err != nil {
		return nil, nil, err
	}
	for k, v := range kv {
		nama, ok := envLibpq[k]
		if !ok {
			diabaikan = append(diabaikan, k)
			continue
		}
		if strings.ContainsAny(v, "\x00\r\n") {
			return nil, nil, fmt.Errorf("%w: nilai %q mengandung karakter terlarang", errDSN, k)
		}
		env = append(env, nama+"="+v)
	}
	sort.Strings(diabaikan)
	return env, diabaikan, nil
}

func uraiURL(dsn string) (map[string]string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return nil, errDSN
	}
	kv := map[string]string{}
	if h := u.Hostname(); h != "" {
		kv["host"] = h
	}
	if p := u.Port(); p != "" {
		kv["port"] = p
	}
	if u.User != nil {
		if n := u.User.Username(); n != "" {
			kv["user"] = n
		}
		if pw, ok := u.User.Password(); ok {
			kv["password"] = pw
		}
	}
	if db := strings.TrimPrefix(u.Path, "/"); db != "" {
		kv["dbname"] = db
	}
	for k, v := range u.Query() {
		if len(v) > 0 {
			kv[k] = v[len(v)-1]
		}
	}
	return kv, nil
}

// uraiKeyValue menguraikan "k=v k2='v dengan spasi'" sesuai aturan libpq (backslash meloloskan karakter).
func uraiKeyValue(dsn string) (map[string]string, error) {
	kv := map[string]string{}
	r := []rune(dsn)
	i := 0
	lewatiSpasi := func() {
		for i < len(r) && (r[i] == ' ' || r[i] == '\t' || r[i] == '\n' || r[i] == '\r') {
			i++
		}
	}
	for {
		lewatiSpasi()
		if i >= len(r) {
			return kv, nil
		}
		mulai := i
		for i < len(r) && r[i] != '=' && r[i] != ' ' && r[i] != '\t' {
			i++
		}
		kunci := string(r[mulai:i])
		lewatiSpasi()
		if kunci == "" || i >= len(r) || r[i] != '=' {
			return nil, errDSN
		}
		i++
		lewatiSpasi()
		var nilai []rune
		if i < len(r) && r[i] == '\'' {
			i++
			tutup := false
			for i < len(r) {
				if r[i] == '\\' && i+1 < len(r) {
					nilai = append(nilai, r[i+1])
					i += 2
					continue
				}
				if r[i] == '\'' {
					tutup = true
					i++
					break
				}
				nilai = append(nilai, r[i])
				i++
			}
			if !tutup {
				return nil, errDSN
			}
		} else {
			for i < len(r) && r[i] != ' ' && r[i] != '\t' && r[i] != '\n' && r[i] != '\r' {
				if r[i] == '\\' && i+1 < len(r) {
					i++
				}
				nilai = append(nilai, r[i])
				i++
			}
		}
		kv[kunci] = string(nilai)
	}
}
