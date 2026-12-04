package mcpserver

// Data for the web UI's status page: is 9router reachable with our token,
// do the routes this server relies on still answer (they are internal and can
// change between 9router versions), and what did the last runs find.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// TestedVersion is the 9router version the routes were built against.
const TestedVersion = "0.5.119"

// routes are the 9router GET routes the tools read.
var routes = []string{"/api/version", "/api/providers", "/api/combos", "/api/models", "/api/v1/models",
	"/api/provider-nodes", "/api/models/availability", "/api/settings", "/api/usage/stats?period=today"}

// RouteCheck is one route's answer.
type RouteCheck struct {
	Route string `json:"route"`
	Ms    int64  `json:"ms"`
	Error string `json:"error,omitempty"`
}

// Health is the status page.
type Health struct {
	Version       *version     `json:"version,omitempty"`
	TestedVersion string       `json:"tested_version"`
	Routes        []RouteCheck `json:"routes"`
	LastRun       *LastRun     `json:"last_run,omitempty"` // nil: maintain-combos never finished a run
}

// Health checks every route in parallel.
func (d Deps) Health(ctx context.Context) Health {
	h := Health{TestedVersion: TestedVersion, Routes: make([]RouteCheck, len(routes))}
	var (
		wg sync.WaitGroup
		v  version
	)
	for i, r := range routes {
		wg.Go(func() {
			var out any // bodies are dropped (some hold secrets), except the version's
			if r == "/api/version" {
				out = &v
			}
			start := time.Now()
			err := d.Router.Do(ctx, http.MethodGet, r, nil, out)
			h.Routes[i] = RouteCheck{Route: r, Ms: time.Since(start).Milliseconds(), Error: errMsg(err)}
		})
	}
	wg.Wait()
	if v.Current != "" {
		h.Version = &v
	}
	var last LastRun
	if readJSON(filepath.Join(d.StateDir, lastRunFile), &last) == nil {
		h.LastRun = &last
	}
	return h
}

// History returns the kept hourly checks, oldest first.
func (d Deps) History() ([]LastCheck, error) {
	h := []LastCheck{}
	if err := readJSON(filepath.Join(d.StateDir, historyFile), &h); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return h, nil
}

// CooldownCounts counts models in 9router's cooldown per provider alias
// (9router reports provider ids; custom providers by node id).
func (d Deps) CooldownCounts(ctx context.Context) (map[string]int, error) {
	var (
		wg      sync.WaitGroup
		cds     []cooldown
		aliasOf map[string]string
		err     error
	)
	wg.Go(func() { cds, err = d.cooldowns(ctx) })
	wg.Go(func() { _, aliasOf = d.providerNames(ctx) })
	wg.Wait()
	out := map[string]int{}
	for _, c := range cds {
		out[cmp.Or(aliasOf[c.Provider], c.Provider)]++
	}
	return out, err
}

// TestResult is one model test from the web UI.
type TestResult struct {
	Status    int    `json:"status,omitempty"`
	Error     string `json:"error,omitempty"` // empty: the model answered
	Ms        int64  `json:"ms"`
	ToolError string `json:"tool_error,omitempty"`
	ToolMs    int64  `json:"tool_ms,omitempty"` // 0: tool call not tested
}

// TestModel sends a tiny request to id and, with tools, asks for a real tool call.
func (d Deps) TestModel(ctx context.Context, id string, tools bool) TestResult {
	var r TestResult
	start := time.Now()
	r.Status, r.Error = d.pingModel(ctx, id)
	r.Ms = time.Since(start).Milliseconds()
	if tools && r.Error == "" {
		start = time.Now()
		_, r.ToolError = d.toolModel(ctx, id)
		r.ToolMs = max(1, time.Since(start).Milliseconds())
	}
	return r
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
