package mcpserver

// Provider connections: one 9router "connection" is one account/key of a
// provider (a provider can have several). Connections are decoded into a
// struct without any credential field, so keys and tokens are dropped here.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type connection struct {
	ID           string `json:"id"`
	Provider     string `json:"provider"`
	Name         string `json:"name,omitempty"`
	AuthType     string `json:"authType,omitempty"`
	IsActive     *bool  `json:"isActive,omitempty"` // 9router treats a missing value as active
	Priority     int    `json:"priority,omitempty"`
	DefaultModel string `json:"defaultModel,omitempty"`
	TestStatus   string `json:"testStatus,omitempty"`
	LastError    any    `json:"lastError,omitempty"`
	LastErrorAt  any    `json:"lastErrorAt,omitempty"`
	Data         struct {
		EnabledModels []string `json:"enabledModels"`
	} `json:"providerSpecificData"`
}

func (c connection) active() bool { return c.IsActive == nil || *c.IsActive }

// connView is what the AI sees of a connection.
type connView struct {
	ID            string `json:"id"`
	Provider      string `json:"provider"`
	Name          string `json:"name,omitempty"`
	AuthType      string `json:"auth_type,omitempty"`
	Active        bool   `json:"active"`
	Priority      int    `json:"priority,omitempty"`
	DefaultModel  string `json:"default_model,omitempty"`
	TestStatus    string `json:"test_status,omitempty"`
	LastError     any    `json:"last_error,omitempty"`
	LastErrorAt   any    `json:"last_error_at,omitempty"`
	EnabledModels int    `json:"enabled_models,omitempty"` // 0 = the provider's whole catalog
}

func (c connection) view() connView {
	return connView{c.ID, c.Provider, c.Name, c.AuthType, c.active(), c.Priority, c.DefaultModel,
		c.TestStatus, c.LastError, c.LastErrorAt, len(c.Data.EnabledModels)}
}

// healthy: active and not marked failing by 9router's own tests.
func (c connection) healthy() bool {
	return c.active() && c.TestStatus != "unavailable" && c.TestStatus != "error" && c.LastError == nil
}

func (d Deps) connections(ctx context.Context) ([]connection, error) {
	var r struct {
		Connections []connection `json:"connections"`
	}
	err := d.Router.Do(ctx, http.MethodGet, "/api/providers", nil, &r)
	return r.Connections, err
}

type providerListArgs struct {
	Provider     string `json:"provider,omitempty" jsonschema:"keep only connections whose provider id or name contains this text"`
	OnlyProblems bool   `json:"only_problems,omitempty" jsonschema:"only inactive or failing connections"`
}

type providerListOut struct {
	Total       int        `json:"total"`
	Connections []connView `json:"connections"`
}

type connIDArgs struct {
	ConnectionID string `json:"connection_id" jsonschema:"connection id from provider_list"`
}

type modelRef struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type providerModelsOut struct {
	Provider string     `json:"provider"`
	Models   []modelRef `json:"models"`
	Warning  string     `json:"warning,omitempty"`
}

type providerTestArgs struct {
	ConnectionID string `json:"connection_id,omitempty" jsonschema:"test one connection; leave empty to test a group with mode"`
	Mode         string `json:"mode,omitempty" jsonschema:"group to test when no connection_id: all, oauth, free, apikey, compatible, or provider (needs provider)"`
	Provider     string `json:"provider,omitempty" jsonschema:"provider id for mode=provider"`
}

type providerUpdateArgs struct {
	ConnectionID string  `json:"connection_id" jsonschema:"connection id from provider_list"`
	Active       *bool   `json:"active,omitempty" jsonschema:"enable (true) or disable (false) the connection"`
	Priority     *int    `json:"priority,omitempty" jsonschema:"routing priority, 1 = first"`
	DefaultModel *string `json:"default_model,omitempty" jsonschema:"default model of the connection"`
	DryRun       bool    `json:"dry_run,omitempty" jsonschema:"only show what would change"`
}

func addProviderTools(s *mcp.Server, d Deps) {
	addTool(s, &mcp.Tool{
		Name:        "provider_list",
		Description: "List provider connections (accounts/keys) with active state, priority, test status and last error. Never shows credentials.",
		Annotations: readOnly(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a providerListArgs) (*mcp.CallToolResult, providerListOut, error) {
		conns, err := d.connections(ctx)
		if err != nil {
			return nil, providerListOut{}, err
		}
		out := providerListOut{Total: len(conns), Connections: []connView{}}
		for _, c := range conns {
			if (has(c.Provider, a.Provider) || has(c.Name, a.Provider)) && !(a.OnlyProblems && c.healthy()) {
				out.Connections = append(out.Connections, c.view())
			}
		}
		return nil, out, nil
	})

	addTool(s, &mcp.Tool{
		Name:        "provider_models",
		Description: "Models a provider connection offers upstream (live list from the provider, may fall back to 9router's catalog).",
		Annotations: probing(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a connIDArgs) (*mcp.CallToolResult, providerModelsOut, error) {
		if a.ConnectionID == "" {
			return nil, providerModelsOut{}, errors.New("connection_id is required")
		}
		var out providerModelsOut
		err := d.Router.Do(ctx, http.MethodGet, "/api/providers/"+url.PathEscape(a.ConnectionID)+"/models", nil, &out)
		if out.Models == nil {
			out.Models = []modelRef{}
		}
		for i, m := range out.Models {
			if m.ID == "" { // some providers (Gemini) only send name: "models/<id>"
				out.Models[i] = modelRef{ID: strings.TrimPrefix(m.Name, "models/")}
			}
		}
		return nil, out, err
	})

	addTool(s, &mcp.Tool{
		Name:        "provider_test",
		Description: "Test provider connections against their upstream: one connection, or a group (all, oauth, free, apikey, compatible, provider). Updates 9router's test status.",
		Annotations: probing(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a providerTestArgs) (*mcp.CallToolResult, map[string]any, error) {
		out := map[string]any{}
		if a.ConnectionID != "" {
			return nil, out, d.Router.Do(ctx, http.MethodPost, "/api/providers/"+url.PathEscape(a.ConnectionID)+"/test", nil, &out)
		}
		if a.Mode == "" {
			return nil, nil, errors.New("give connection_id or mode")
		}
		body := map[string]string{"mode": a.Mode, "providerId": a.Provider}
		return nil, out, d.Router.Do(ctx, http.MethodPost, "/api/providers/test-batch", body, &out)
	})

	if !d.AllowWrite {
		return
	}
	addTool(s, &mcp.Tool{
		Name:        "provider_update",
		Description: "Enable/disable a provider connection, or change its priority or default model. Use dry_run=true first.",
		Annotations: changing(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a providerUpdateArgs) (*mcp.CallToolResult, done, error) {
		body := map[string]any{}
		if a.Active != nil {
			body["isActive"] = *a.Active
		}
		if a.Priority != nil {
			if *a.Priority < 1 {
				return nil, done{}, errors.New("priority must be >= 1")
			}
			body["priority"] = *a.Priority
		}
		if a.DefaultModel != nil {
			body["defaultModel"] = *a.DefaultModel
		}
		if a.ConnectionID == "" || len(body) == 0 {
			return nil, done{}, errors.New("connection_id and at least one of active, priority, default_model are required")
		}
		out := done{DryRun: a.DryRun, Action: "update connection " + a.ConnectionID, Result: body}
		err := d.change("provider_update", a, a.DryRun, func() error {
			var r struct {
				Connection connection `json:"connection"`
			}
			err := d.Router.Do(ctx, http.MethodPut, "/api/providers/"+url.PathEscape(a.ConnectionID), body, &r)
			out.Result = r.Connection.view()
			return err
		})
		return nil, out, err
	})
}
