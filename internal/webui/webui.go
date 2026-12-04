// Package webui serves a small management page for what only 9routermcp knows:
// the combos maintain-combos keeps (order, pruned and dropped models), the
// last model check per provider, and the audit log. Everything else belongs
// in 9router's own dashboard.
//
// Security: loopback listener only (config), login with the MCP token into an
// HMAC-signed HttpOnly SameSite=Strict cookie, Host check against DNS
// rebinding, Origin check on every change (other ports of 127.0.0.1 count as
// same-site, so SameSite alone is not enough), strict CSP, no credentials shown.
package webui

import (
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"9routermcp/internal/audit"
	"9routermcp/internal/auth"
	"9routermcp/internal/config"
	"9routermcp/internal/mcpserver"
)

//go:embed static
var static embed.FS

const (
	cookieName = "ninerouter_mcp_ui" // distinct from 9router's own auth_token on the same host
	sessionTTL = 12 * time.Hour
	maxBody    = 64 << 10
)

// Options configure the UI.
type Options struct {
	Deps        mcpserver.Deps
	Token       string // the MCP token: login secret and cookie signing key
	AuditFile   string
	AgentCombos []string
	AllowWrite  bool // combo edits; off = read-only page
}

// Handler returns the UI with its JSON API.
func Handler(o Options) http.Handler {
	files, _ := fs.Sub(static, "static")
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(files))
	mux.HandleFunc("POST /api/login", o.login)
	mux.HandleFunc("POST /api/logout", func(w http.ResponseWriter, _ *http.Request) {
		setSession(w, "", -1)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/providers", o.session(o.providers))
	mux.HandleFunc("GET /api/combos", o.session(o.combos))
	mux.HandleFunc("PUT /api/combos/{name}", o.session(o.setCombo))
	mux.HandleFunc("GET /api/audit", o.session(o.audit))
	return guard(mux)
}

// guard adds security headers and refuses foreign hosts and cross-origin changes.
func guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		if host, _, err := net.SplitHostPort(r.Host); err != nil || !config.Loopback(host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("Origin") != "http://"+r.Host {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (o Options) sign(exp string) string {
	m := hmac.New(sha256.New, []byte(o.Token))
	m.Write([]byte("9routermcp-ui:" + exp))
	return hex.EncodeToString(m.Sum(nil))
}

func (o Options) validSession(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	exp, mac, ok := strings.Cut(c.Value, ".")
	t, err := strconv.ParseInt(exp, 10, 64)
	return ok && err == nil && time.Now().Unix() < t && hmac.Equal([]byte(mac), []byte(o.sign(exp)))
}

func (o Options) session(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !o.validSession(r) {
			writeErr(w, http.StatusUnauthorized, errors.New("login required"))
			return
		}
		next(w, r)
	}
}

func (o Options) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("bad request"))
		return
	}
	if !auth.New(o.Token, "").Valid(in.Token) {
		writeErr(w, http.StatusUnauthorized, errors.New("wrong token"))
		return
	}
	exp := strconv.FormatInt(time.Now().Add(sessionTTL).Unix(), 10)
	setSession(w, exp+"."+o.sign(exp), int(sessionTTL.Seconds()))
	w.WriteHeader(http.StatusNoContent)
}

func setSession(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func (o Options) providers(w http.ResponseWriter, r *http.Request) {
	c, err := o.Deps.Counts(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, c)
}

func (o Options) combos(w http.ResponseWriter, r *http.Request) {
	l, err := o.Deps.ComboStates(r.Context(), o.AgentCombos)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]any{"write": o.AllowWrite, "combos": l})
}

func (o Options) setCombo(w http.ResponseWriter, r *http.Request) {
	if !o.AllowWrite {
		writeErr(w, http.StatusForbidden, errors.New("read-only: start 9routermcp with -allow-write"))
		return
	}
	var in struct {
		Full []string `json:"full"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("bad request"))
		return
	}
	switch err := o.Deps.SetComboFull(r.Context(), r.PathValue("name"), in.Full); {
	case errors.Is(err, mcpserver.ErrBusy):
		writeErr(w, http.StatusConflict, err)
	case err != nil:
		writeErr(w, http.StatusBadRequest, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (o Options) audit(w http.ResponseWriter, _ *http.Request) {
	l, err := audit.Tail(o.AuditFile, 500)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, l)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}
