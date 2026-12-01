package mcpserver

// overview: one call that answers "is 9router healthy and up to date?".
// Each section fails on its own so one broken endpoint does not hide the rest.

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type connSummary struct {
	Total    int            `json:"total"`
	Active   int            `json:"active"`
	Inactive int            `json:"inactive"`
	Status   map[string]int `json:"by_test_status"`
	Problems []connView     `json:"problems" jsonschema:"active connections that failed their last test or have an error"`
}

type overviewOut struct {
	Version      *version          `json:"version,omitempty"`
	Connections  *connSummary      `json:"connections,omitempty"`
	ActiveModels *int              `json:"active_models,omitempty"`
	Combos       *int              `json:"combos,omitempty"`
	Cooldowns    *int              `json:"models_in_cooldown,omitempty" jsonschema:"list them with active_models cooldowns=true"`
	Errors       map[string]string `json:"errors,omitempty"`
}

type usageArgs struct {
	Period string `json:"period,omitempty" jsonschema:"today, 24h, 7d (default), 30d, 60d or all"`
}

func addStatusTools(s *mcp.Server, d Deps) {
	addTool(s, &mcp.Tool{
		Name:        "overview",
		Description: "9router at a glance: version and available update, connection health, number of active models, combos and models in cooldown.",
		Annotations: readOnly(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, overviewOut, error) {
		out := overviewOut{Errors: map[string]string{}}
		fail := func(section string, err error) bool {
			if err != nil {
				out.Errors[section] = err.Error()
			}
			return err != nil
		}
		if v, err := d.version(ctx); !fail("version", err) {
			out.Version = &v
		}
		if conns, err := d.connections(ctx); !fail("connections", err) {
			sum := &connSummary{Total: len(conns), Status: map[string]int{}, Problems: []connView{}}
			for _, c := range conns {
				if !c.active() {
					sum.Inactive++
					continue
				}
				sum.Active++
				sum.Status[c.TestStatus]++
				if !c.healthy() {
					sum.Problems = append(sum.Problems, c.view())
				}
			}
			out.Connections = sum
		}
		if served, err := d.activeModels(ctx); !fail("active_models", err) {
			n := 0
			for _, m := range served {
				if m.OwnedBy != "combo" {
					n++
				}
			}
			out.ActiveModels = &n
		}
		if list, err := d.combos(ctx); !fail("combos", err) {
			n := len(list)
			out.Combos = &n
		}
		if cds, err := d.cooldowns(ctx); !fail("cooldowns", err) {
			n := len(cds)
			out.Cooldowns = &n
		}
		return nil, out, nil
	})

	addTool(s, &mcp.Tool{
		Name:        "usage_stats",
		Description: "Request and token usage statistics of 9router for a period.",
		Annotations: readOnly(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a usageArgs) (*mcp.CallToolResult, map[string]any, error) {
		if a.Period == "" {
			a.Period = "7d"
		}
		if !slices.Contains([]string{"today", "24h", "7d", "30d", "60d", "all"}, a.Period) {
			return nil, nil, errors.New("period must be today, 24h, 7d, 30d, 60d or all")
		}
		out := map[string]any{}
		return nil, out, d.Router.Do(ctx, http.MethodGet, "/api/usage/stats?period="+a.Period, nil, &out)
	})
}
