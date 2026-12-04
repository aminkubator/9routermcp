package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9routermcp/internal/router"
)

// A broken route shows as an error, the version still arrives, and no route
// body (/api/settings holds a password hash) reaches the status page.
func TestHealth(t *testing.T) {
	h := newHarness(t, Deps{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/models/availability" {
			http.NotFound(w, r)
			return
		}
		h.fake.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	d := Deps{Router: router.New(srv.URL, "tok"), StateDir: t.TempDir()}

	got := d.Health(context.Background())
	var broken []string
	for _, r := range got.Routes {
		if r.Error != "" {
			broken = append(broken, r.Route)
		}
	}
	if strings.Join(broken, ",") != "/api/models/availability" || got.Version == nil || got.Version.Current != "0.5.119" || got.LastRun != nil {
		t.Fatalf("health = %+v, broken %v", got, broken)
	}
	if b, _ := json.Marshal(got); strings.Contains(string(b), "SECRET") {
		t.Fatalf("a route body leaked: %s", b)
	}
}
