package app

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"9routermcp/internal/config"
)

type bearer struct{}

func (bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer tok")
	return http.DefaultTransport.RoundTrip(r)
}

// A client connected before a server restart must keep working without
// reconnecting: MCP clients such as ZeroClaw do not set up a new session.
func TestClientSurvivesServerRestart(t *testing.T) {
	vars := map[string]string{"NINEROUTERMCP_TOKEN": "tok", "NINEROUTERMCP_ROUTER_TOKEN": "x"}
	env := func(k string) string { return vars[k] }
	cfg, err := config.Parse(nil, env, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	start := func() http.Handler {
		s, err := New(cfg, "test", slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		return s.http.Handler
	}
	var current atomic.Value
	current.Store(start())
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current.Load().(http.Handler).ServeHTTP(w, r)
	}))
	defer ts.Close()

	ctx := t.Context()
	tr := &mcp.StreamableClientTransport{Endpoint: ts.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer{}}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	if _, err := cs.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	current.Store(start()) // the restart: a new process knows no sessions
	if _, err := cs.ListTools(ctx, nil); err != nil {
		t.Fatalf("after a server restart: %v", err)
	}
}
