package webui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"9routermcp/internal/mcpserver"
	"9routermcp/internal/router"
)

const tok = "secret-token"

func newUI(t *testing.T, write bool) (http.Handler, string) {
	dir := t.TempDir()
	state := `{"Agent":{"full":["a/x","b/y"],"applied":["a/x","b/y"]}}`
	if err := os.WriteFile(filepath.Join(dir, "combos.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/models" { // only a maintain run asks: it stays busy long enough to see the 409
			time.Sleep(100 * time.Millisecond)
		}
		w.Write([]byte(`{"combos":[{"id":"1","name":"Agent","models":["a/x","b/y"]}]}`))
	}))
	t.Cleanup(fake.Close)
	deps := mcpserver.Deps{Router: router.New(fake.URL, "tok"), StateDir: dir}
	return Handler(Options{Deps: deps, Token: tok, AuditFile: filepath.Join(dir, "audit.jsonl"), AllowWrite: write}), dir
}

func do(h http.Handler, method, path, body string, mod func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1:8094"+path, strings.NewReader(body))
	if method != http.MethodGet {
		r.Header.Set("Origin", "http://127.0.0.1:8094")
	}
	if mod != nil {
		mod(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func login(t *testing.T, h http.Handler) *http.Cookie {
	w := do(h, "POST", "/api/login", `{"token":"`+tok+`"}`, nil)
	if w.Code != http.StatusNoContent {
		t.Fatalf("login: %d %s", w.Code, w.Body)
	}
	c := w.Result().Cookies()[0]
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie must be HttpOnly and SameSite=Strict: %+v", c)
	}
	return c
}

func TestLoginAndSession(t *testing.T) {
	h, _ := newUI(t, true)
	if w := do(h, "GET", "/api/audit", "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("no session: %d", w.Code)
	}
	if w := do(h, "POST", "/api/login", `{"token":"wrong"}`, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", w.Code)
	}
	c := login(t, h)
	if w := do(h, "GET", "/api/audit", "", func(r *http.Request) { r.AddCookie(c) }); w.Code != http.StatusOK {
		t.Fatalf("with session: %d %s", w.Code, w.Body)
	}
	exp, _, _ := strings.Cut(c.Value, ".")
	far := strconv.FormatInt(time.Now().Add(1000*time.Hour).Unix(), 10)
	old := strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10)
	o := Options{Token: tok}
	for name, v := range map[string]string{
		"forged mac":        far + "." + strings.Repeat("0", 64),
		"extended expiry":   far + "." + c.Value[len(exp)+1:],
		"expired":           old + "." + o.sign(old),
		"other token's key": exp + "." + Options{Token: "other"}.sign(exp),
	} {
		bad := &http.Cookie{Name: cookieName, Value: v}
		if w := do(h, "GET", "/api/audit", "", func(r *http.Request) { r.AddCookie(bad) }); w.Code != http.StatusUnauthorized {
			t.Errorf("%s cookie accepted: %d", name, w.Code)
		}
	}
}

func TestGuard(t *testing.T) {
	h, _ := newUI(t, true)
	c := login(t, h)
	withCookie := func(r *http.Request) { r.AddCookie(c) }
	// DNS rebinding: a foreign name resolving to 127.0.0.1
	if w := do(h, "GET", "/api/audit", "", func(r *http.Request) { withCookie(r); r.Host = "evil.example:8094" }); w.Code != http.StatusForbidden {
		t.Errorf("foreign host: %d", w.Code)
	}
	// another local port (e.g. a page on 9router's dashboard) is same-site but not same-origin
	for _, origin := range []string{"", "http://127.0.0.1:20128", "null"} {
		w := do(h, "PUT", "/api/combos/Agent", `{"full":["b/y","a/x"]}`, func(r *http.Request) { withCookie(r); r.Header.Set("Origin", origin) })
		if w.Code != http.StatusForbidden {
			t.Errorf("origin %q: %d", origin, w.Code)
		}
	}
	w := do(h, "GET", "/", "", nil)
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") || strings.Contains(csp, "unsafe") {
		t.Errorf("CSP: %q", csp)
	}
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "app.js") {
		t.Errorf("index: %d", w.Code)
	}
}

func TestSetComboReadOnly(t *testing.T) {
	h, _ := newUI(t, false)
	c := login(t, h)
	w := do(h, "PUT", "/api/combos/Agent", `{"full":["b/y","a/x"]}`, func(r *http.Request) { r.AddCookie(c) })
	if w.Code != http.StatusForbidden {
		t.Fatalf("read-only edit: %d", w.Code)
	}
}

func TestSetCombo(t *testing.T) {
	h, dir := newUI(t, true)
	c := login(t, h)
	put := func(body string) int {
		return do(h, "PUT", "/api/combos/Agent", body, func(r *http.Request) { r.AddCookie(c) }).Code
	}
	if code := put(`{"full":["b/y","evil/model"]}`); code != http.StatusBadRequest {
		t.Errorf("unknown model: %d", code)
	}
	if code := put(`{"full":["b/y"]}`); code != http.StatusNoContent {
		t.Fatalf("drop: %d", code)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "combos.json"))
	if !strings.Contains(string(b), `"dropped": [`) || !strings.Contains(string(b), `"a/x"`) {
		t.Errorf("a/x must move to dropped: %s", b)
	}
	if code := put(`{"full":["a/x","b/y"]}`); code != http.StatusNoContent {
		t.Fatalf("restore: %d", code)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "combos.json")); strings.Contains(string(b), "dropped") {
		t.Errorf("restored model still dropped: %s", b)
	}
}

func TestRunAndTestChecks(t *testing.T) {
	ro, _ := newUI(t, false)
	c := login(t, ro)
	with := func(r *http.Request) { r.AddCookie(c) }
	if w := do(ro, "POST", "/api/run", `{"dry_run":false}`, with); w.Code != http.StatusForbidden {
		t.Errorf("real run while read-only: %d", w.Code)
	}
	if w := do(ro, "POST", "/api/run", `{"dry_run":true}`, with); w.Code != http.StatusAccepted {
		t.Fatalf("dry run: %d %s", w.Code, w.Body)
	}
	if w := do(ro, "POST", "/api/run", `{"dry_run":true}`, with); w.Code != http.StatusConflict {
		t.Errorf("second run at once: %d", w.Code)
	}
	for _, m := range []string{"", "a b", strings.Repeat("x", 201)} {
		if w := do(ro, "POST", "/api/test", `{"model":"`+m+`"}`, with); w.Code != http.StatusBadRequest {
			t.Errorf("model %q: %d", m, w.Code)
		}
	}
	if w := do(ro, "PUT", "/api/combos/Agent/agent", `{"agent":true}`, with); w.Code != http.StatusForbidden {
		t.Errorf("agent flag while read-only: %d", w.Code)
	}
}
