package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"9routermcp/internal/audit"
	"9routermcp/internal/router"
)

// fake9r is a tiny stand-in for the 9router management API.
type fake9r struct {
	mu       sync.Mutex
	calls    []string // "METHOD /path?query body"
	settings map[string]any
	combos   []map[string]any
	version  map[string]any
	context  map[string]int // context_length per served model id (unset: not reported)
}

func (f *fake9r) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("x-9r-cli-token") != "tok" {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":"Unauthorized"}`))
		return
	}
	body, _ := io.ReadAll(r.Body)
	call := r.Method + " " + r.URL.RequestURI()
	if len(body) > 0 {
		call += " " + string(body)
	}
	if r.Method != http.MethodGet {
		f.calls = append(f.calls, call)
	}
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	switch r.Method + " " + r.URL.Path {
	case "GET /api/version":
		reply(f.version)
	case "GET /api/providers":
		reply(map[string]any{"connections": []map[string]any{
			{"id": "c1", "provider": "claude", "name": "work", "authType": "oauth", "isActive": true, "testStatus": "active",
				"accessToken": "SECRET-ACCESS", "refreshToken": "SECRET-REFRESH", "apiKey": "SECRET-KEY",
				"providerSpecificData": map[string]any{"enabledModels": []string{"a", "b"}, "cookie": "SECRET-COOKIE"}},
			{"id": "c2", "provider": "openrouter", "isActive": true, "testStatus": "unavailable", "lastError": "429 rate limited"},
			{"id": "c3", "provider": "groq", "isActive": false},
			{"id": "c4", "provider": "kilocode", "testStatus": "active"}, // active, serves no model
		}})
	case "GET /api/v1/models":
		data := []map[string]any{
			{"id": "fast", "owned_by": "combo"},
			{"id": "cc/claude-sonnet-5", "owned_by": "cc"},
			{"id": "cc/claude-opus-5", "owned_by": "cc"},
			{"id": "openrouter/x-ai/grok-4", "owned_by": "openrouter"},
		}
		for _, m := range data {
			if n, ok := f.context[m["id"].(string)]; ok {
				m["context_length"] = n
			}
		}
		reply(map[string]any{"object": "list", "data": data})
	case "GET /api/models": // catalog: unserved model listed first
		reply(map[string]any{"models": []map[string]any{
			{"provider": "anthropic", "routedModel": "anthropic/claude-x", "name": "Claude X"},
			{"provider": "anthropic", "routedModel": "anthropic/claude-y", "name": "Claude Y"},
			{"provider": "claude", "routedModel": "cc/claude-sonnet-5", "name": "Claude Sonnet 5"},
		}})
	case "GET /api/provider-nodes":
		reply(map[string]any{"nodes": []map[string]any{{"id": "n1", "name": "My Local", "prefix": "lls"}}})
	case "GET /api/providers/c1/models":
		reply(map[string]any{"provider": "gemini", "models": []map[string]any{{"name": "models/gemini-x"}, {"id": "y", "name": "Y"}}})
	case "GET /api/models/availability":
		reply(map[string]any{"models": []map[string]any{{"provider": "openrouter", "model": "__all", "status": "unavailable"}}})
	case "GET /api/combos":
		reply(map[string]any{"combos": f.combos})
	case "GET /api/settings":
		reply(f.settings)
	case "PATCH /api/settings":
		var p map[string]any
		json.Unmarshal(body, &p)
		for k, v := range p {
			f.settings[k] = v
		}
		reply(f.settings)
	case "POST /api/models/test": // models of alias "bad" fail
		var m map[string]string
		json.Unmarshal(body, &m)
		if strings.HasPrefix(m["model"], "bad/") {
			reply(map[string]any{"ok": false, "status": 503, "error": "quota"})
		} else {
			reply(map[string]any{"ok": true, "status": 200, "error": nil})
		}
	case "POST /v1/chat/completions": // models named *notool* answer with text
		var m map[string]any
		json.Unmarshal(body, &m)
		msg := map[string]any{"content": "I cannot read files"}
		if !strings.Contains(m["model"].(string), "notool") {
			msg = map[string]any{"tool_calls": []map[string]any{{"function": map[string]any{"name": "read_file", "arguments": `{"path":"/etc/hostname"}`}}}}
		}
		reply(map[string]any{"choices": []map[string]any{{"message": msg}}})
	case "PUT /api/combos/id-fail": // a save that breaks off a run
		w.WriteHeader(http.StatusInternalServerError)
	case "POST /api/combos":
		var c map[string]any
		json.Unmarshal(body, &c)
		c["id"] = "new-id"
		f.combos = append(f.combos, c)
		w.WriteHeader(http.StatusCreated)
		reply(c)
	default:
		reply(map[string]any{"ok": true})
	}
}

func (f *fake9r) writes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

type harness struct {
	sess    *mcp.ClientSession
	fake    *fake9r
	fakeURL string
	audit   string
}

func newHarness(t *testing.T, d Deps) *harness {
	t.Helper()
	h := &harness{audit: filepath.Join(t.TempDir(), "audit.jsonl"), fake: &fake9r{
		settings: map[string]any{"comboStrategy": "fallback", "password": "SECRET-HASH",
			"comboStrategies": map[string]any{"old": map[string]any{"fallbackStrategy": "round-robin", "x": 1.0}}},
		combos:  []map[string]any{{"id": "id-old", "name": "old", "models": []string{"cc/claude-opus-5"}}},
		version: map[string]any{"currentVersion": "0.5.119", "latestVersion": "0.5.120", "hasUpdate": true},
	}}
	srv9 := httptest.NewServer(h.fake)
	t.Cleanup(srv9.Close)
	h.fakeURL = srv9.URL
	d.Router = router.New(srv9.URL, "tok")
	var err error
	if d.Audit, err = audit.Open(h.audit); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Audit.Close() })
	ct, st := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := New(d, "test").Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	h.sess, err = mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.sess.Close() })
	return h
}

func (h *harness) tools(t *testing.T) []string {
	res, err := h.sess.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
	}
	sort.Strings(names)
	return names
}

// call returns the raw JSON result and the error text ("" when the tool succeeded).
func (h *harness) call(t *testing.T, name string, args map[string]any) (string, string) {
	t.Helper()
	res, err := h.sess.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: protocol error: %v", name, err)
	}
	if res.IsError {
		return "", res.Content[0].(*mcp.TextContent).Text
	}
	b, _ := json.Marshal(res.StructuredContent)
	return string(b), ""
}

func TestToolsFollowFlags(t *testing.T) {
	read := []string{"active_models", "combo_list", "model_check", "model_counts", "model_search", "model_test", "overview", "provider_list",
		"provider_models", "provider_test", "routing_settings", "usage_stats"}
	if got := newHarness(t, Deps{}).tools(t); !reflect.DeepEqual(got, read) {
		t.Fatalf("default tools = %v", got)
	}
	all := append(read, "combo_delete", "combo_upsert", "cooldown_clear", "model_toggle", "provider_update", "routing_update", "update_9router")
	sort.Strings(all)
	if got := newHarness(t, Deps{AllowWrite: true, AllowUpdate: true}).tools(t); !reflect.DeepEqual(got, all) {
		t.Fatalf("all tools = %v", got)
	}
}

func TestNoSecretsLeak(t *testing.T) {
	h := newHarness(t, Deps{AllowWrite: true})
	for _, tool := range []string{"provider_list", "overview", "routing_settings", "combo_list"} {
		out, e := h.call(t, tool, nil)
		if e != "" || strings.Contains(out, "SECRET") {
			t.Fatalf("%s leaked or failed: %s %s", tool, out, e)
		}
	}
	out, _ := h.call(t, "provider_list", map[string]any{"only_problems": true})
	if !strings.Contains(out, `"id":"c2"`) || strings.Contains(out, `"id":"c1"`) || !strings.Contains(out, `"id":"c3"`) {
		t.Fatalf("only_problems: %s", out)
	}
}

func TestActiveModelsAndOverview(t *testing.T) {
	h := newHarness(t, Deps{})
	out, e := h.call(t, "active_models", map[string]any{"provider": "cc"})
	if e != "" || !strings.Contains(out, `"cc":["cc/claude-sonnet-5","cc/claude-opus-5"]`) || strings.Contains(out, "grok") || !strings.Contains(out, `"total":2`) {
		t.Fatalf("active_models: %s %s", out, e)
	}
	if strings.Contains(out, `"cooldowns"`) || !strings.Contains(out, `"cooldown_count":0`) {
		t.Fatalf("cooldown list without cooldowns=true: %s", out)
	}
	out, _ = h.call(t, "active_models", map[string]any{"cooldowns": true})
	if !strings.Contains(out, `"cooldown_count":1`) || !strings.Contains(out, `"status":"unavailable"`) {
		t.Fatalf("active_models cooldowns=true: %s", out)
	}
	out, _ = h.call(t, "overview", nil)
	for _, want := range []string{`"active_models":3`, `"combos":1`, `"hasUpdate":true`, `"inactive":1`, `"models_in_cooldown":1`} {
		if !strings.Contains(out, want) {
			t.Errorf("overview lacks %s: %s", want, out)
		}
	}
}

func TestComboUpsert(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "combos.json"), []byte(`{"old":{"full":["pruned/m","cc/claude-opus-5"],"applied":["cc/claude-opus-5"]}}`), 0o600)
	h := newHarness(t, Deps{AllowWrite: true, StateDir: dir})
	if _, e := h.call(t, "combo_upsert", map[string]any{"name": "bad name", "models": []string{"x"}}); !strings.Contains(e, "invalid") {
		t.Fatalf("bad name: %q", e)
	}
	if _, e := h.call(t, "combo_upsert", map[string]any{"name": "c", "models": []string{"a", "a"}}); !strings.Contains(e, "unique") {
		t.Fatalf("dup models: %q", e)
	}
	args := map[string]any{"name": "fast2", "models": []string{"cc/claude-sonnet-5", "typo/model"}, "strategy": "round-robin", "dry_run": true}
	out, e := h.call(t, "combo_upsert", args)
	if e != "" || !strings.Contains(out, "typo/model is not served") || len(h.fake.writes()) != 0 {
		t.Fatalf("dry run: %s %s %v", out, e, h.fake.writes())
	}
	args["dry_run"] = false
	if _, e := h.call(t, "combo_upsert", args); e != "" {
		t.Fatal(e)
	}
	w := h.fake.writes()
	// a new combo gets the valid- prefix
	if len(w) != 2 || !strings.HasPrefix(w[0], `POST /api/combos {"models":["cc/claude-sonnet-5","typo/model"],"name":"valid-fast2"}`) ||
		!strings.Contains(w[1], `"valid-fast2":{"fallbackStrategy":"round-robin"}`) ||
		!strings.Contains(w[1], `"old":{"fallbackStrategy":"round-robin","x":1}`) {
		t.Fatalf("writes = %v", w)
	}
	// rename (prefixed) keeps the old combo's extra strategy fields and its state under the new name
	if _, e := h.call(t, "combo_upsert", map[string]any{"name": "old", "rename_to": "older", "models": []string{"cc/claude-opus-5"}}); e != "" {
		t.Fatal(e)
	}
	w = h.fake.writes()
	if !strings.HasPrefix(w[2], `PUT /api/combos/id-old {"models":["cc/claude-opus-5"],"name":"valid-older"}`) ||
		!strings.Contains(w[3], `"valid-older":{"fallbackStrategy":"round-robin","x":1}`) || strings.Contains(w[3], `"old":`) {
		t.Fatalf("rename writes = %v", w[2:])
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "combos.json")); !strings.Contains(string(b), `"valid-older": {
    "full": [
      "pruned/m",`) || strings.Contains(string(b), `"old"`) {
		t.Fatalf("state = %s", b)
	}
	// judge alone updates the entry, keeping the strategy
	if _, e := h.call(t, "combo_upsert", map[string]any{"name": "valid-older", "models": []string{"cc/claude-opus-5"}, "judge_model": "cc/claude-sonnet-5"}); e != "" {
		t.Fatal(e)
	}
	w = h.fake.writes()
	if !strings.Contains(w[5], `"valid-older":{"fallbackStrategy":"round-robin","judgeModel":"cc/claude-sonnet-5","x":1}`) {
		t.Fatalf("judge writes = %v", w[4:])
	}
	// keep_name skips the prefix
	if _, e := h.call(t, "combo_upsert", map[string]any{"name": "plain", "keep_name": true, "models": []string{"cc/claude-opus-5"}}); e != "" {
		t.Fatal(e)
	}
	if w = h.fake.writes(); !strings.Contains(w[6], `"name":"plain"`) {
		t.Fatalf("keep_name writes = %v", w[6:])
	}
	log, _ := os.ReadFile(h.audit)
	if n := strings.Count(string(log), `"tool":"combo_upsert"`); n != 5 {
		t.Errorf("audit entries = %d, want 5:\n%s", n, log)
	}
}

func TestModelSearchServedFirstBeforeLimit(t *testing.T) {
	h := newHarness(t, Deps{})
	out, e := h.call(t, "model_search", map[string]any{"query": "claude", "limit": 1})
	if e != "" || !strings.Contains(out, `"id":"cc/claude-sonnet-5"`) || !strings.Contains(out, `"matches":4`) {
		t.Fatalf("model_search: %s %s", out, e)
	}
	// cc/claude-opus-5 is served but missing from the static catalog
	out, e = h.call(t, "model_search", map[string]any{"query": "opus"})
	if e != "" || !strings.Contains(out, `{"id":"cc/claude-opus-5","served":true}`) {
		t.Fatalf("model_search: %s %s", out, e)
	}
}

func TestComboDeleteDropsStrategy(t *testing.T) {
	h := newHarness(t, Deps{AllowWrite: true})
	if _, e := h.call(t, "combo_delete", map[string]any{"name": "old"}); e != "" {
		t.Fatal(e)
	}
	if w := h.fake.writes(); len(w) != 2 || w[0] != "DELETE /api/combos/id-old" || w[1] != `PATCH /api/settings {"comboStrategies":{}}` {
		t.Fatalf("writes = %v", w)
	}
}

func TestProviderModelsIDFromName(t *testing.T) {
	out, e := newHarness(t, Deps{}).call(t, "provider_models", map[string]any{"connection_id": "c1"})
	if e != "" || !strings.Contains(out, `[{"id":"gemini-x"},{"id":"y","name":"Y"}]`) {
		t.Fatalf("provider_models: %s %s", out, e)
	}
}

func TestModelToggleEnablesOneIDPerCall(t *testing.T) {
	h := newHarness(t, Deps{AllowWrite: true})
	if _, e := h.call(t, "model_toggle", map[string]any{"models": []string{"noslash"}, "enabled": true}); !strings.Contains(e, "alias/model") {
		t.Fatalf("bad id: %q", e)
	}
	h.call(t, "model_toggle", map[string]any{"models": []string{"cc/a", "cc/b"}, "enabled": true})
	h.call(t, "model_toggle", map[string]any{"models": []string{"cc/a", "cc/b"}, "enabled": false})
	want := []string{
		"DELETE /api/models/disabled?id=a&providerAlias=cc",
		"DELETE /api/models/disabled?id=b&providerAlias=cc",
		`POST /api/models/disabled {"ids":["a","b"],"providerAlias":"cc"}`,
	}
	if got := h.fake.writes(); !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %q", got)
	}
}

func TestUpdate(t *testing.T) {
	h := newHarness(t, Deps{AllowUpdate: true})
	if out, e := h.call(t, "update_9router", map[string]any{"dry_run": true}); e != "" || !strings.Contains(out, "0.5.119 → 0.5.120") || len(h.fake.writes()) != 0 {
		t.Fatalf("dry run: %s %s", out, e)
	}
	h.call(t, "update_9router", nil)
	if w := h.fake.writes(); len(w) != 1 || w[0] != "POST /api/version/update" {
		t.Fatalf("writes = %v", w)
	}
	h.fake.version["hasUpdate"] = false
	if out, _ := h.call(t, "update_9router", nil); !strings.Contains(out, "nothing to do") || len(h.fake.writes()) != 1 {
		t.Fatalf("latest: %s", out)
	}
}

func TestRoutingUpdateOnlyRoutingKeys(t *testing.T) {
	h := newHarness(t, Deps{AllowWrite: true})
	if _, e := h.call(t, "routing_update", map[string]any{"combo_strategy": "random"}); !strings.Contains(e, "must be one of") {
		t.Fatalf("bad strategy: %q", e)
	}
	h.call(t, "routing_update", map[string]any{"combo_strategy": "smart", "combo_sticky_limit": 2})
	if w := h.fake.writes(); len(w) != 1 || w[0] != `PATCH /api/settings {"comboStickyRoundRobinLimit":2,"comboStrategy":"smart"}` {
		t.Fatalf("writes = %v", w)
	}
}

func TestModelCheck(t *testing.T) {
	h := newHarness(t, Deps{})
	got, e := h.call(t, "model_check", map[string]any{"models": []string{"bad/1", "cc/a", "bad/2", "bad/3", "bad/4", "bad/5", "cc/b"}})
	if e != "" {
		t.Fatal(e)
	}
	var out modelCheckOut
	json.Unmarshal([]byte(got), &out)
	if out.Tested != 7 || !reflect.DeepEqual(out.Working, map[string][]string{"cc": {"cc/a", "cc/b"}}) || len(out.Failed) != 5 {
		t.Fatalf("model_check = %s", got)
	}
	// served models of the matching provider by default, combos excluded
	got, _ = h.call(t, "model_check", map[string]any{"provider": "cc"})
	if !strings.Contains(got, `"tested":2`) || strings.Contains(got, "fast") {
		t.Fatalf("model_check provider = %s", got)
	}
}

func TestCheckModelsRetriesTimeouts(t *testing.T) {
	var mu sync.Mutex
	calls := map[string]int{}
	test := func(_ context.Context, id string) (int, string) {
		mu.Lock()
		defer mu.Unlock()
		calls[id]++
		if id == "s/dead" || calls[id] == 1 && id != "s/fast" {
			return 0, "9router: HTTP 500: The operation was aborted due to timeout"
		}
		return 0, ""
	}
	out := Deps{}.checkModels(context.Background(), []string{"s/slow", "s/fast", "s/dead"}, test, nil)
	if out.Tested != 3 || !reflect.DeepEqual(out.Working, map[string][]string{"s": {"s/fast", "s/slow"}}) ||
		len(out.Failed) != 1 || out.Failed[0].Model != "s/dead" || calls["s/fast"] != 1 {
		t.Fatalf("checkModels = %+v, calls %v", out, calls)
	}
}

func TestMaintainCombos(t *testing.T) {
	h := newHarness(t, Deps{})
	h.fake.combos = []map[string]any{
		{"id": "id-old", "name": "old", "models": []string{"cc/b", "bad/x", "user/added"}},
		{"id": "id-dead", "name": "dead", "models": []string{"bad/y"}},
	}
	dir := t.TempDir()
	state := filepath.Join(dir, "combos.json")
	// cc/a was pruned earlier and works again; user/gone was removed by the user
	os.WriteFile(state, []byte(`{"old":{"full":["cc/a","cc/b","bad/x","user/gone"],"applied":["cc/b","bad/x","user/gone"]}}`), 0o600)
	d := Deps{Router: router.New(h.fakeURL, "tok"), StateDir: dir}
	rep, err := d.MaintainCombos(context.Background(), MaintainOpts{})
	if err != nil {
		t.Fatal(err)
	}
	// Valid-* come from served models only; openrouter has 1 working model, too few for a new combo
	want := map[string][]string{
		"old":       {"cc/a", "cc/b", "user/added"},
		"Valid-cc":  {"cc/claude-opus-5", "cc/claude-sonnet-5"},
		"Valid-All": {"cc/claude-opus-5", "cc/claude-sonnet-5", "openrouter/x-ai/grok-4"},
	}
	if !reflect.DeepEqual(rep.Changed, want) || !reflect.DeepEqual(rep.Empty, []string{"dead"}) {
		t.Fatalf("report = %+v", rep)
	}
	w := strings.Join(h.fake.writes(), "\n")
	if !strings.Contains(w, `PUT /api/combos/id-old {"models":["cc/a","cc/b","user/added"],"name":"old"}`) ||
		!strings.Contains(w, `POST /api/combos {"models":["cc/claude-opus-5","cc/claude-sonnet-5"],"name":"Valid-cc"}`) ||
		!strings.Contains(w, `"Valid-cc":{"fallbackStrategy":"round-robin"}`) {
		t.Fatalf("writes = %s", w)
	}
	b, _ := os.ReadFile(state)
	if !strings.Contains(string(b), `"full": [
      "cc/a",
      "cc/b",
      "bad/x",
      "user/added"
    ]`) || !strings.Contains(string(b), `"dead"`) {
		t.Fatalf("state = %s", b)
	}
}

func TestModelCheckTools(t *testing.T) {
	h := newHarness(t, Deps{})
	got, e := h.call(t, "model_check", map[string]any{"models": []string{"cc/a", "cc/notool", "bad/1"}, "tools": true})
	var out modelCheckOut
	json.Unmarshal([]byte(got), &out)
	if e != "" || !reflect.DeepEqual(out.Working, map[string][]string{"cc": {"cc/a"}}) || len(out.Failed) != 2 ||
		!strings.Contains(got, "without calling the tool") {
		t.Fatalf("model_check tools = %s %s", got, e)
	}
}

func TestMaintainAgentCombos(t *testing.T) {
	h := newHarness(t, Deps{})
	h.fake.combos = []map[string]any{
		{"id": "id-a", "name": "agent", "models": []string{"cc/claude-opus-5", "cc/notool"}},
		{"id": "id-b", "name": "agent2", "models": []string{"cc/claude-sonnet-5"}},
	}
	dir := t.TempDir()
	state := filepath.Join(dir, "combos.json")
	// the user took grok out of agent2: it must not come back
	os.WriteFile(state, []byte(`{"agent2":{"full":["cc/claude-sonnet-5","openrouter/x-ai/grok-4"],"applied":["cc/claude-sonnet-5","openrouter/x-ai/grok-4"]}}`), 0o600)
	d := Deps{Router: router.New(h.fakeURL, "tok"), StateDir: dir}
	rep, err := d.MaintainCombos(context.Background(), MaintainOpts{Agent: []string{"agent", "agent2", "missing"}})
	if err != nil {
		t.Fatal(err)
	}
	// cc/notool answers pings but not tools; grok is a strong model of a provider agent lacked
	if !reflect.DeepEqual(rep.Changed["agent"], []string{"cc/claude-opus-5", "openrouter/x-ai/grok-4"}) || rep.Changed["agent2"] != nil {
		t.Fatalf("report = %+v", rep)
	}
	b, _ := os.ReadFile(state)
	if !strings.Contains(string(b), `"dropped": [
      "openrouter/x-ai/grok-4"`) {
		t.Fatalf("state = %s", b)
	}

	// a window below minAgentContext keeps a model out of agent combos: grok is
	// not added, and a member that shrank is taken out (opus stays: unreported)
	h.fake.combos = []map[string]any{{"id": "id-c", "name": "agent3", "models": []string{"cc/claude-opus-5", "cc/claude-sonnet-5"}}}
	h.fake.context = map[string]int{"openrouter/x-ai/grok-4": 16385, "cc/claude-sonnet-5": 32000}
	if rep, err = d.MaintainCombos(context.Background(), MaintainOpts{Agent: []string{"agent3"}}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rep.Changed["agent3"], []string{"cc/claude-opus-5"}) {
		t.Fatalf("small context: %+v", rep)
	}
}

func TestStrongName(t *testing.T) {
	for id, want := range map[string]bool{
		"ag/claude-opus-4-6-thinking":                  true,
		"gemini/gemini-3.6-flash":                      true, // "gemini" is not "mini"
		"groq/openai/gpt-oss-120b":                     true,
		"openrouter/nvidia/nemotron-3-ultra-550b-a55b": true,
		"qwen/qwen3-235b-a22b":                         true,
		"groq/llama-3.2-3b":                            false,
		"x/gpt-oss-20b":                                false,
		"gh/gpt-4.1-mini":                              false,
		"gemini/gemini-2.5-flash-lite":                 false,
		"gh/copilot-search-a":                          false,
		"cf/qwen3-coder-30b-a3b":                       false,
	} {
		if strongName(id) != want {
			t.Errorf("strongName(%s) = %v", id, !want)
		}
	}
}

func TestModelCounts(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, Deps{StateDir: dir})
	if got, e := h.call(t, "model_counts", map[string]any{}); e != "" || got != `{"combos":1,"connected_without_models":["kilocode"],"names":{"cc":"claude"},"providers":{"cc":[2,0],"openrouter":[1,0]},"unchecked":["cc","openrouter"]}` {
		t.Fatalf("before any check: %s %s", got, e)
	}
	d := Deps{Router: router.New(h.fakeURL, "tok"), StateDir: dir}
	if _, err := d.MaintainCombos(context.Background(), MaintainOpts{}); err != nil {
		t.Fatal(err)
	}
	got, _ := h.call(t, "model_counts", map[string]any{})
	if !strings.Contains(got, `"providers":{"cc":[2,2],"openrouter":[1,1]}}`) || !strings.Contains(got, `"checked_at":"20`) {
		t.Fatalf("after check: %s", got)
	}
}

func TestExtraArgsIgnored(t *testing.T) {
	h := newHarness(t, Deps{})
	for _, tool := range []string{"model_counts", "overview", "active_models"} {
		if _, e := h.call(t, tool, map[string]any{"reason": "models add this"}); e != "" {
			t.Fatalf("%s rejected an extra argument: %s", tool, e)
		}
	}
}

func TestMergeStateOrder(t *testing.T) {
	// unchanged combo: pruned "c" keeps its place
	st := &comboState{Full: []string{"a", "c", "b"}, Applied: []string{"a", "b"}}
	if got := mergeState(st, []string{"a", "b"}); !slices.Equal(got.Full, []string{"a", "c", "b"}) {
		t.Fatalf("unchanged: %v", got.Full)
	}
	// outside edit: new order wins, removed "x" is dropped, pruned "c" stays before "a"
	st = &comboState{Full: []string{"c", "x", "a"}, Applied: []string{"x", "a"}}
	got := mergeState(st, []string{"n", "a"})
	if !slices.Equal(got.Full, []string{"n", "c", "a"}) || !slices.Equal(got.Dropped, []string{"x"}) {
		t.Fatalf("edited: full %v dropped %v", got.Full, got.Dropped)
	}
	// reorder: the new first model stays first
	st = &comboState{Full: []string{"p", "q"}, Applied: []string{"p", "q"}}
	if got = mergeState(st, []string{"g", "p", "q"}); !slices.Equal(got.Full, []string{"g", "p", "q"}) {
		t.Fatalf("reorder: %v", got.Full)
	}
}

func TestGeneratedUncensored(t *testing.T) {
	working := map[string][]string{"yt": {"yt/a-uncensored", "yt/b"}, "hf": {"hf/x-Abliterated-70b", "hf/off"}, "Uncensored": {"Uncensored/p", "Uncensored/q"}}
	served := map[string]bool{"yt/a-uncensored": true, "hf/x-Abliterated-70b": true, "Uncensored/p": true, "Uncensored/q": true}
	got := generated(working, served, []combo{{Name: "Valid-yt"}})
	want := map[string][]string{
		// Valid-yt kept with 1 because it exists; Valid-hf (1, new) is not created;
		// the provider aliased Uncensored gets no combo of its own (same name)
		"Valid-yt":  {"yt/a-uncensored"},
		"Valid-All": {"Uncensored/p", "Uncensored/q", "hf/x-Abliterated-70b", "yt/a-uncensored"},
		uncensored:  {"Uncensored/p", "Uncensored/q", "hf/x-Abliterated-70b", "yt/a-uncensored"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("generated = %v", got)
	}
}
