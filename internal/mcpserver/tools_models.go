package mcpserver

// Models. "Active" means what 9router itself serves on /v1/models: combos plus
// the models of active connections, minus disabled ones. Cooldowns come from
// /api/models/availability (models temporarily locked after upstream errors).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type servedModel struct {
	ID            string `json:"id"`
	OwnedBy       string `json:"owned_by"`
	ContextLength int    `json:"context_length"` // 0 = not reported
}

// activeModels returns what 9router serves right now.
func (d Deps) activeModels(ctx context.Context) ([]servedModel, error) {
	var r struct {
		Data []servedModel `json:"data"`
	}
	err := d.Router.Do(ctx, http.MethodGet, "/api/v1/models", nil, &r)
	return r.Data, err
}

type cooldown struct {
	Provider       string `json:"provider"`
	Model          string `json:"model"`
	Status         string `json:"status"`
	Until          any    `json:"until,omitempty"`
	ConnectionID   string `json:"connectionId,omitempty"`
	ConnectionName string `json:"connectionName,omitempty"`
	LastError      any    `json:"lastError,omitempty"`
}

func (d Deps) cooldowns(ctx context.Context) ([]cooldown, error) {
	var r struct {
		Models []cooldown `json:"models"`
	}
	err := d.Router.Do(ctx, http.MethodGet, "/api/models/availability", nil, &r)
	for i := range r.Models { // raw provider errors run to kilobytes; agents pay for every byte
		c := &r.Models[i]
		c.ConnectionID = ""
		if c.LastError != nil {
			c.LastError = clip(fmt.Sprint(c.LastError), 120)
		}
	}
	return r.Models, err
}

type activeModelsArgs struct {
	Provider  string `json:"provider,omitempty" jsonschema:"keep only models of providers whose alias contains this text (e.g. cc, gh, openrouter)"`
	Query     string `json:"query,omitempty" jsonschema:"keep only model ids containing this text"`
	Cooldowns bool   `json:"cooldowns,omitempty" jsonschema:"also list the models in cooldown (often 100+ entries)"`
}

type activeModelsOut struct {
	Total         int                 `json:"total"`
	Combos        []string            `json:"combos"`
	Providers     map[string][]string `json:"providers" jsonschema:"provider alias -> served model ids"`
	CooldownCount int                 `json:"cooldown_count"`
	Cooldowns     []cooldown          `json:"cooldowns,omitempty" jsonschema:"models or connections locked after errors (only with cooldowns=true)"`
}

// Counts is the model_counts answer, also shown by the web UI.
type Counts struct {
	CheckedAt string            `json:"checked_at,omitempty" jsonschema:"time of the last hourly check (UTC); empty = never ran"`
	Combos    int               `json:"combos"`
	Providers map[string][2]int `json:"providers" jsonschema:"provider alias -> [served now, working at last check]"`
	Names     map[string]string `json:"names,omitempty" jsonschema:"provider alias -> provider name"`
	NoModels  []string          `json:"connected_without_models,omitempty" jsonschema:"providers with an active connection that serve no model now"`
	Unchecked []string          `json:"unchecked,omitempty" jsonschema:"providers not in the last check (added since): their working count is unknown, not 0; run model_check on them"`
}

// knownAliases names built-in providers that have no model in 9router's static
// catalog (their models are fetched live). Taken from the 9router 0.5.119 registry.
// shortcut: static list, an alias added by a later 9router version shows without a name.
var knownAliases = map[string]string{
	"ag": "antigravity", "gc": "gemini-cli", "gh": "github", "oc": "opencode", "qd": "qoder", "mmf": "mimo-free",
}

// providerNames maps model id prefixes (aliases) to provider names: built-in
// providers from the static catalog, custom ones from their provider nodes.
// It also returns provider id -> alias, to match connections to served models.
// Best effort: an alias missing here just has no name.
func (d Deps) providerNames(ctx context.Context) (names, aliasOf map[string]string) {
	names = maps.Clone(knownAliases)
	aliasOf = map[string]string{}
	for a, id := range knownAliases {
		aliasOf[id] = a
	}
	var cat struct {
		Models []catalogModel `json:"models"`
	}
	if d.Router.Do(ctx, http.MethodGet, "/api/models", nil, &cat) == nil {
		for _, m := range cat.Models {
			if alias, _, ok := splitModel(m.RoutedModel); ok && names[alias] == "" {
				names[alias] = m.Provider
				aliasOf[m.Provider] = alias
			}
		}
	}
	var nodes struct {
		Nodes []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Prefix string `json:"prefix"`
		} `json:"nodes"`
	}
	if d.Router.Do(ctx, http.MethodGet, "/api/provider-nodes", nil, &nodes) == nil {
		for _, n := range nodes.Nodes {
			if n.Prefix != "" {
				names[n.Prefix] = n.Name
				aliasOf[n.ID] = n.Prefix
			}
		}
	}
	return names, aliasOf
}

type modelSearchArgs struct {
	Query         string `json:"query,omitempty" jsonschema:"text in model id, name or alias (e.g. sonnet, gpt-5, flash)"`
	Provider      string `json:"provider,omitempty" jsonschema:"text in provider id or alias"`
	ConnectedOnly bool   `json:"connected_only,omitempty" jsonschema:"only models 9router serves now"`
	Limit         int    `json:"limit,omitempty" jsonschema:"max results, default 50, max 200"`
}

type catalogModel struct {
	Provider    string         `json:"provider"`
	Model       string         `json:"model"`
	Name        string         `json:"name"`
	RoutedModel string         `json:"routedModel"`
	Alias       string         `json:"alias"`
	Caps        map[string]any `json:"caps"`
}

type foundModel struct {
	ID     string         `json:"id" jsonschema:"id to use in requests and combos"`
	Name   string         `json:"name,omitempty"`
	Alias  string         `json:"alias,omitempty"`
	Served bool           `json:"served" jsonschema:"true when 9router serves it now"`
	Caps   map[string]any `json:"caps,omitempty"`
}

type modelSearchOut struct {
	Matches int          `json:"matches"`
	Models  []foundModel `json:"models"`
}

type modelTestArgs struct {
	Model string `json:"model" jsonschema:"model id or combo name, e.g. cc/claude-sonnet-5"`
	Kind  string `json:"kind,omitempty" jsonschema:"llm (default), embedding, image, tts, stt"`
}

type modelToggleArgs struct {
	Models  []string `json:"models" jsonschema:"full model ids, e.g. [\"cc/claude-opus-5\"]"`
	Enabled bool     `json:"enabled" jsonschema:"true = enable (serve again), false = disable"`
	DryRun  bool     `json:"dry_run,omitempty" jsonschema:"only show what would change"`
}

type cooldownClearArgs struct {
	Provider string `json:"provider" jsonschema:"provider id from active_models.cooldowns"`
	Model    string `json:"model" jsonschema:"model from active_models.cooldowns (__all for a whole connection)"`
	DryRun   bool   `json:"dry_run,omitempty" jsonschema:"only show what would change"`
}

// splitModel splits "alias/model" at the first slash.
func splitModel(id string) (alias, model string, ok bool) {
	alias, model, ok = strings.Cut(id, "/")
	return alias, model, ok && alias != "" && model != ""
}

func addModelTools(s *mcp.Server, d Deps) {
	addTool(s, &mcp.Tool{
		Name:        "active_models",
		Description: "Every model 9router serves right now, grouped by provider, plus combos and the number of models in cooldown (list with cooldowns=true). For counts only use model_counts.",
		Annotations: readOnly(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a activeModelsArgs) (*mcp.CallToolResult, activeModelsOut, error) {
		served, err := d.activeModels(ctx)
		if err != nil {
			return nil, activeModelsOut{}, err
		}
		out := activeModelsOut{Combos: []string{}, Providers: map[string][]string{}}
		for _, m := range served {
			if !has(m.ID, a.Query) {
				continue
			}
			if m.OwnedBy == "combo" {
				if a.Provider == "" {
					out.Combos = append(out.Combos, m.ID)
					out.Total++
				}
			} else if has(m.OwnedBy, a.Provider) {
				out.Providers[m.OwnedBy] = append(out.Providers[m.OwnedBy], m.ID)
				out.Total++
			}
		}
		cds, err := d.cooldowns(ctx)
		if err != nil {
			return nil, out, err
		}
		for _, c := range cds {
			if has(c.Provider, a.Provider) && has(c.Model, a.Query) {
				out.CooldownCount++
				if a.Cooldowns {
					out.Cooldowns = append(out.Cooldowns, c)
				}
			}
		}
		return nil, out, nil
	})

	addTool(s, &mcp.Tool{
		Name:        "model_counts",
		Description: "Connected providers (with names): models served now and models that passed the last hourly check, plus active connections serving no model. One call answers 'which providers / how many valid models'; no need for provider_list or active_models.",
		Annotations: readOnly(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, Counts, error) {
		out, err := d.Counts(ctx)
		return nil, out, err
	})

	addTool(s, &mcp.Tool{
		Name:        "model_search",
		Description: "Search 9router's model catalog (all known providers, disabled models excluded) to find ids for combos; served=true marks models usable now.",
		Annotations: readOnly(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a modelSearchArgs) (*mcp.CallToolResult, modelSearchOut, error) {
		var cat struct {
			Models []catalogModel `json:"models"`
		}
		if err := d.Router.Do(ctx, http.MethodGet, "/api/models", nil, &cat); err != nil {
			return nil, modelSearchOut{}, err
		}
		served, err := d.activeModels(ctx)
		if err != nil {
			return nil, modelSearchOut{}, err
		}
		live := map[string]bool{}
		for _, m := range served {
			live[m.ID] = true
		}
		limit := min(a.Limit, 200)
		if limit <= 0 {
			limit = 50
		}
		out := modelSearchOut{Models: []foundModel{}}
		seen := map[string]bool{}
		for _, m := range cat.Models {
			id := m.RoutedModel
			if !(has(id, a.Query) || has(m.Name, a.Query) || has(m.Alias, a.Query)) ||
				!(has(m.Provider, a.Provider) || has(id, a.Provider)) || (a.ConnectedOnly && !live[id]) {
				continue
			}
			out.Models = append(out.Models, foundModel{ID: id, Name: m.Name, Alias: m.Alias, Served: live[id], Caps: m.Caps})
			seen[id] = true
		}
		// Served models fetched live from a provider are not in the static catalog.
		for _, m := range served {
			if !seen[m.ID] && m.OwnedBy != "combo" && has(m.ID, a.Query) && has(m.ID, a.Provider) {
				out.Models = append(out.Models, foundModel{ID: m.ID, Served: true})
			}
		}
		// Served first, then cut: usable models must not fall off the limit.
		sort.SliceStable(out.Models, func(i, j int) bool { return out.Models[i].Served && !out.Models[j].Served })
		out.Matches = len(out.Models)
		out.Models = out.Models[:min(len(out.Models), limit)]
		return nil, out, nil
	})

	addTool(s, &mcp.Tool{
		Name:        "model_test",
		Description: "Send a tiny real request through 9router to check a model or combo works end to end (uses a little quota).",
		Annotations: probing(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a modelTestArgs) (*mcp.CallToolResult, map[string]any, error) {
		if a.Model == "" {
			return nil, nil, errors.New("model is required")
		}
		if a.Kind == "" {
			a.Kind = "llm"
		}
		out := map[string]any{}
		return nil, out, d.Router.Do(ctx, http.MethodPost, "/api/models/test", map[string]string{"model": a.Model, "kind": a.Kind}, &out)
	})

	if !d.AllowWrite {
		return
	}
	addTool(s, &mcp.Tool{
		Name:        "model_toggle",
		Description: "Disable models so 9router stops serving them, or enable them again. Use dry_run=true first.",
		Annotations: changing(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a modelToggleArgs) (*mcp.CallToolResult, done, error) {
		byAlias := map[string][]string{}
		for _, id := range a.Models {
			alias, model, ok := splitModel(id)
			if !ok {
				return nil, done{}, errors.New("model ids must look like alias/model, got " + id)
			}
			byAlias[alias] = append(byAlias[alias], model)
		}
		if len(byAlias) == 0 {
			return nil, done{}, errors.New("models is required")
		}
		verb := "disable"
		if a.Enabled {
			verb = "enable"
		}
		out := done{DryRun: a.DryRun, Action: verb + " " + strings.Join(a.Models, ", ")}
		err := d.change("model_toggle", a, a.DryRun, func() error {
			for alias, ids := range byAlias {
				if !a.Enabled {
					if err := d.Router.Do(ctx, http.MethodPost, "/api/models/disabled", map[string]any{"providerAlias": alias, "ids": ids}, nil); err != nil {
						return err
					}
					continue
				}
				// One id per call: 9router enables the whole provider when id is missing.
				for _, id := range ids {
					q := url.Values{"providerAlias": {alias}, "id": {id}}
					if err := d.Router.Do(ctx, http.MethodDelete, "/api/models/disabled?"+q.Encode(), nil, nil); err != nil {
						return err
					}
				}
			}
			return nil
		})
		return nil, out, err
	})

	addTool(s, &mcp.Tool{
		Name:        "cooldown_clear",
		Description: "Clear a model cooldown (and an 'unavailable' mark) so 9router routes to it again. Use dry_run=true first.",
		Annotations: changing(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a cooldownClearArgs) (*mcp.CallToolResult, done, error) {
		if a.Provider == "" || a.Model == "" {
			return nil, done{}, errors.New("provider and model are required")
		}
		out := done{DryRun: a.DryRun, Action: "clear cooldown " + a.Provider + " " + a.Model}
		err := d.change("cooldown_clear", a, a.DryRun, func() error {
			return d.Router.Do(ctx, http.MethodPost, "/api/models/availability",
				map[string]string{"action": "clearCooldown", "provider": a.Provider, "model": a.Model}, nil)
		})
		return nil, out, err
	})
}

// Counts reads served models now and the working counts of the last hourly check.
func (d Deps) Counts(ctx context.Context) (Counts, error) {
	// independent 9router reads of seconds each (/api/v1/models, /api/models): run them together
	var (
		wg             sync.WaitGroup
		served         []servedModel
		conns          []connection
		names, aliasOf map[string]string
		err, connErr   error
	)
	wg.Go(func() { served, err = d.activeModels(ctx) })
	wg.Go(func() { names, aliasOf = d.providerNames(ctx) })
	wg.Go(func() { conns, connErr = d.connections(ctx) })
	wg.Wait()
	if err != nil {
		return Counts{}, err
	}
	var last lastCheck
	if b, err := os.ReadFile(filepath.Join(d.StateDir, lastCheckFile)); err == nil {
		_ = json.Unmarshal(b, &last) // missing or bad file: no working counts
	}
	out := Counts{CheckedAt: last.CheckedAt, Providers: map[string][2]int{}, Names: map[string]string{}}
	for _, m := range served {
		if m.OwnedBy == "combo" {
			out.Combos++
			continue
		}
		if n := names[m.OwnedBy]; n != "" && n != m.OwnedBy {
			out.Names[m.OwnedBy] = n
		}
		c := out.Providers[m.OwnedBy]
		c[0]++
		c[1] = last.Working[m.OwnedBy]
		out.Providers[m.OwnedBy] = c
		if last.Tested[m.OwnedBy] == 0 && !slices.Contains(out.Unchecked, m.OwnedBy) {
			out.Unchecked = append(out.Unchecked, m.OwnedBy)
		}
	}
	if connErr != nil {
		return out, connErr
	}
	for _, c := range conns {
		alias := cmp.Or(aliasOf[c.Provider], c.Provider)
		if _, served := out.Providers[alias]; c.active() && !served && !slices.Contains(out.NoModels, c.Provider) {
			out.NoModels = append(out.NoModels, c.Provider)
		}
	}
	return out, nil
}
