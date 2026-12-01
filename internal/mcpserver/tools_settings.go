package mcpserver

// Routing settings and 9router updates. Settings are decoded into a struct
// with only the routing fields, so passwords, OIDC secrets and tunnel config
// never reach the AI, and routing_update can only write those fields.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type routing struct {
	ComboStrategy              string                    `json:"comboStrategy"`
	ComboStickyRoundRobinLimit int                       `json:"comboStickyRoundRobinLimit"`
	StickyRoundRobinLimit      int                       `json:"stickyRoundRobinLimit"`
	ComboStrategies            map[string]map[string]any `json:"comboStrategies,omitempty"`
}

func (r routing) strategyOf(combo string) string {
	if s, ok := r.ComboStrategies[combo]["fallbackStrategy"].(string); ok && s != "" {
		return s
	}
	return r.ComboStrategy
}

func (d Deps) routing(ctx context.Context) (routing, error) {
	var r routing
	err := d.Router.Do(ctx, http.MethodGet, "/api/settings", nil, &r)
	return r, err
}

type version struct {
	Current   string `json:"currentVersion"`
	Latest    string `json:"latestVersion"`
	HasUpdate bool   `json:"hasUpdate"`
}

func (d Deps) version(ctx context.Context) (version, error) {
	var v version
	err := d.Router.Do(ctx, http.MethodGet, "/api/version", nil, &v)
	return v, err
}

type routingUpdateArgs struct {
	ComboStrategy       string `json:"combo_strategy,omitempty" jsonschema:"default strategy for combos without their own: fallback, round-robin, smart, fusion"`
	ComboStickyLimit    *int   `json:"combo_sticky_limit,omitempty" jsonschema:"requests a combo round-robin stays on one model before moving on"`
	ProviderStickyLimit *int   `json:"provider_sticky_limit,omitempty" jsonschema:"requests round-robin stays on one connection of a provider"`
	DryRun              bool   `json:"dry_run,omitempty" jsonschema:"only show what would change"`
}

type updateArgs struct {
	DryRun bool `json:"dry_run,omitempty" jsonschema:"only show current and latest version"`
}

func addSettingsTools(s *mcp.Server, d Deps) {
	addTool(s, &mcp.Tool{
		Name:        "routing_settings",
		Description: "Routing settings: default combo strategy, sticky round-robin limits and per-combo strategies.",
		Annotations: readOnly(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, routing, error) {
		r, err := d.routing(ctx)
		return nil, r, err
	})

	if d.AllowWrite {
		addTool(s, &mcp.Tool{
			Name:        "routing_update",
			Description: "Change the default combo strategy or the sticky round-robin limits. Use dry_run=true first.",
			Annotations: changing(),
		}, func(ctx context.Context, _ *mcp.CallToolRequest, a routingUpdateArgs) (*mcp.CallToolResult, done, error) {
			body := map[string]any{}
			if a.ComboStrategy != "" {
				if !slices.Contains(strategies, a.ComboStrategy) {
					return nil, done{}, fmt.Errorf("combo_strategy must be one of %s", strings.Join(strategies, ", "))
				}
				body["comboStrategy"] = a.ComboStrategy
			}
			for key, v := range map[string]*int{"comboStickyRoundRobinLimit": a.ComboStickyLimit, "stickyRoundRobinLimit": a.ProviderStickyLimit} {
				if v != nil {
					if *v < 1 || *v > 1000 {
						return nil, done{}, errors.New("sticky limits must be between 1 and 1000")
					}
					body[key] = *v
				}
			}
			if len(body) == 0 {
				return nil, done{}, errors.New("nothing to change")
			}
			out := done{DryRun: a.DryRun, Action: "update routing settings", Result: body}
			err := d.change("routing_update", a, a.DryRun, func() error {
				return d.Router.Do(ctx, http.MethodPatch, "/api/settings", body, nil)
			})
			return nil, out, err
		})
	}

	if !d.AllowUpdate {
		return
	}
	addTool(s, &mcp.Tool{
		Name:        "update_9router",
		Description: "Update 9router to the latest version. 9router restarts, so requests in flight fail and the proxy is down for a short while. Use dry_run=true first.",
		Annotations: changing(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a updateArgs) (*mcp.CallToolResult, done, error) {
		v, err := d.version(ctx)
		if err != nil {
			return nil, done{}, err
		}
		if !v.HasUpdate {
			return nil, done{Action: "nothing to do: " + v.Current + " is the latest", Result: v}, nil
		}
		out := done{DryRun: a.DryRun, Action: fmt.Sprintf("update 9router %s → %s", v.Current, v.Latest), Result: v}
		err = d.change("update_9router", v, a.DryRun, func() error {
			var r map[string]any
			err := d.Router.Do(ctx, http.MethodPost, "/api/version/update", nil, &r)
			out.Result = r
			return err
		})
		return nil, out, err
	})
}
