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
	"context"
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
	"sync"
	"time"
	"unicode"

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
	AllowWrite  bool // combo edits and real maintain runs; off = read-only page (dry runs and tests still work)

	run *runner
}

// runner is the one maintain-combos run the UI may have going.
type runner struct {
	mu       sync.Mutex
	dryRun   bool
	started  time.Time
	progress *mcpserver.Progress
	last     *mcpserver.LastRun // nil while running
}

func (r *runner) running() bool { return !r.started.IsZero() && r.last == nil }

// Handler returns the UI with its JSON API.
func Handler(o Options) http.Handler {
	files, _ := fs.Sub(static, "static")
	o.run = &runner{}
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
	mux.HandleFunc("PUT /api/combos/{name}/agent", o.session(o.setAgent))
	mux.HandleFunc("GET /api/audit", o.session(o.audit))
	mux.HandleFunc("GET /api/health", o.session(o.health))
	mux.HandleFunc("GET /api/run", o.session(o.runStatus))
	mux.HandleFunc("POST /api/run", o.session(o.startRun))
	mux.HandleFunc("POST /api/test", o.session(o.testModel))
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
	if !decode(w, r, &in) {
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
	var (
		wg        sync.WaitGroup
		counts    mcpserver.Counts
		cooldowns map[string]int
		err       error
	)
	wg.Go(func() { counts, err = o.Deps.Counts(r.Context()) })
	wg.Go(func() { cooldowns, _ = o.Deps.CooldownCounts(r.Context()) }) // extra column only
	wg.Wait()
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	history, err := o.Deps.History()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, map[string]any{"counts": counts, "cooldowns": cooldowns, "history": history[max(0, len(history)-24):]}) // the trend shows 24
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
	if !decode(w, r, &in) {
		return
	}
	writeResult(w, o.Deps.SetComboFull(r.Context(), r.PathValue("name"), in.Full))
}

// decode reads a small JSON body; false means the error answer is written.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("bad request"))
		return false
	}
	return true
}

// writeResult answers a state edit: 409 while maintain-combos runs.
func writeResult(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, mcpserver.ErrBusy):
		writeErr(w, http.StatusConflict, err)
	case err != nil:
		writeErr(w, http.StatusBadRequest, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (o Options) setAgent(w http.ResponseWriter, r *http.Request) {
	if !o.AllowWrite {
		writeErr(w, http.StatusForbidden, errors.New("read-only: start 9routermcp with -allow-write"))
		return
	}
	var in struct {
		Agent bool `json:"agent"`
	}
	if !decode(w, r, &in) {
		return
	}
	writeResult(w, o.Deps.SetComboAgent(r.Context(), r.PathValue("name"), in.Agent, o.AgentCombos))
}

func (o Options) startRun(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DryRun bool `json:"dry_run"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !in.DryRun && !o.AllowWrite {
		writeErr(w, http.StatusForbidden, errors.New("read-only: only a dry run is allowed without -allow-write"))
		return
	}
	run := o.run
	run.mu.Lock()
	defer run.mu.Unlock()
	if run.running() {
		writeErr(w, http.StatusConflict, errors.New("a run is already going"))
		return
	}
	progress := &mcpserver.Progress{}
	run.dryRun, run.started, run.progress, run.last = in.DryRun, time.Now(), progress, nil
	go func() {
		// not the request's context: the run outlives it; a full run takes a minute or two
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		last := mcpserver.LastRun{Started: run.started}
		var err error
		last.MaintainReport, err = o.Deps.MaintainCombos(ctx, mcpserver.MaintainOpts{Agent: o.AgentCombos, DryRun: in.DryRun, NoWait: true, Progress: progress})
		if err != nil {
			last.Error = err.Error()
		}
		last.Finished = time.Now()
		run.mu.Lock()
		defer run.mu.Unlock()
		run.last = &last
	}()
	w.WriteHeader(http.StatusAccepted)
}

func (o Options) runStatus(w http.ResponseWriter, _ *http.Request) {
	run := o.run
	run.mu.Lock()
	defer run.mu.Unlock()
	out := map[string]any{"running": run.running(), "dry_run": run.dryRun, "write": o.AllowWrite, "last": run.last}
	if !run.started.IsZero() {
		out["done"], out["total"] = run.progress.Done.Load(), run.progress.Total.Load()
	}
	writeJSON(w, out)
}

func (o Options) testModel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Model string `json:"model"`
		Tools bool   `json:"tools"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Model == "" || len(in.Model) > 200 || strings.ContainsFunc(in.Model, unicode.IsSpace) {
		writeErr(w, http.StatusBadRequest, errors.New("model: one id such as cc/claude-sonnet-5"))
		return
	}
	writeJSON(w, o.Deps.TestModel(r.Context(), in.Model, in.Tools))
}

func (o Options) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, o.Deps.Health(r.Context()))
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
