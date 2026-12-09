package mcpserver

// Combos: a named list of models 9router tries with a strategy (fallback =
// in order, round-robin, smart, fusion). The model list lives in /api/combos,
// the per-combo strategy in settings.comboStrategies[name].fallbackStrategy.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var (
	comboNameRe = regexp.MustCompile(`^[a-zA-Z0-9_.\-]{1,64}$`) // 9router's own rule, plus a length cap
	strategies  = []string{"fallback", "round-robin", "smart", "fusion"}
)

// newPrefix marks combos this server creates or renames (user's wish); keep_name skips it.
// Lowercase on purpose: "Valid-" (autoPrefix) is reserved for the generated combos.
const newPrefix = "valid-"

func withPrefix(name string) string {
	if strings.HasPrefix(strings.ToLower(name), newPrefix) {
		return name
	}
	return newPrefix + name
}

type combo struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Models []string `json:"models"`
	Kind   string   `json:"kind,omitempty"`
}

type comboView struct {
	combo
	Strategy string `json:"strategy" jsonschema:"routing strategy in effect (per-combo or the global default)"`
}

func (d Deps) combos(ctx context.Context) ([]combo, error) {
	var r struct {
		Combos []combo `json:"combos"`
	}
	err := d.Router.Do(ctx, http.MethodGet, "/api/combos", nil, &r)
	return r.Combos, err
}

type comboListArgs struct {
	Query string `json:"query,omitempty" jsonschema:"keep only combos whose name or models contain this text"`
}

type comboListOut struct {
	DefaultStrategy string      `json:"default_strategy"`
	Combos          []comboView `json:"combos"`
}

type comboUpsertArgs struct {
	Name     string   `json:"name" jsonschema:"combo name (letters, digits, . _ -); created when it does not exist"`
	Models   []string `json:"models" jsonschema:"ordered model ids (alias/model) or other combo names; replaces the whole list"`
	Strategy string   `json:"strategy,omitempty" jsonschema:"fallback, round-robin, smart or fusion; empty keeps the current one"`
	Judge    string   `json:"judge_model,omitempty" jsonschema:"fusion only: model that merges the answers; empty keeps the current one"`
	RenameTo string   `json:"rename_to,omitempty" jsonschema:"new name for an existing combo"`
	KeepName bool     `json:"keep_name,omitempty" jsonschema:"use name / rename_to exactly as given; set only when the user asks for a name without the valid- prefix"`
	DryRun   bool     `json:"dry_run,omitempty" jsonschema:"only show what would change"`
}

type comboUpsertOut struct {
	done
	Warnings []string `json:"warnings,omitempty"`
}

type comboDeleteArgs struct {
	Name   string `json:"name" jsonschema:"combo name"`
	DryRun bool   `json:"dry_run,omitempty" jsonschema:"only show what would change"`
}

func findCombo(list []combo, name string) *combo {
	i := slices.IndexFunc(list, func(c combo) bool { return c.Name == name })
	if i < 0 {
		return nil
	}
	return &list[i]
}

func addComboTools(s *mcp.Server, d Deps) {
	addTool(s, &mcp.Tool{
		Name:        "combo_list",
		Description: "List combos with their ordered models and routing strategy.",
		Annotations: readOnly(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a comboListArgs) (*mcp.CallToolResult, comboListOut, error) {
		list, err := d.combos(ctx)
		if err != nil {
			return nil, comboListOut{}, err
		}
		rt, err := d.routing(ctx)
		if err != nil {
			return nil, comboListOut{}, err
		}
		out := comboListOut{DefaultStrategy: rt.ComboStrategy, Combos: []comboView{}}
		for _, c := range list {
			if has(c.Name, a.Query) || slices.ContainsFunc(c.Models, func(m string) bool { return has(m, a.Query) }) {
				out.Combos = append(out.Combos, comboView{c, rt.strategyOf(c.Name)})
			}
		}
		return nil, out, nil
	})

	if !d.AllowWrite {
		return
	}
	addTool(s, &mcp.Tool{
		Name:        "combo_upsert",
		Description: "Create a combo or replace its model list; optionally set its strategy or rename it. New combos and new names get the valid- prefix unless keep_name=true. Warns about models 9router does not serve. Use dry_run=true first.",
		Annotations: changing(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a comboUpsertArgs) (*mcp.CallToolResult, comboUpsertOut, error) {
		list, err := d.combos(ctx)
		if err != nil {
			return nil, comboUpsertOut{}, err
		}
		cur := findCombo(list, a.Name)
		if !a.KeepName {
			if cur == nil {
				a.Name = withPrefix(a.Name)
				cur = findCombo(list, a.Name)
			}
			if a.RenameTo != "" {
				a.RenameTo = withPrefix(a.RenameTo)
			}
		}
		if err := validateCombo(a); err != nil {
			return nil, comboUpsertOut{}, err
		}
		if cur == nil && a.RenameTo != "" {
			return nil, comboUpsertOut{}, fmt.Errorf("combo %q does not exist, cannot rename", a.Name)
		}
		if a.RenameTo != "" && findCombo(list, a.RenameTo) != nil {
			return nil, comboUpsertOut{}, fmt.Errorf("combo %q already exists", a.RenameTo)
		}
		out := comboUpsertOut{}
		check := a.Models
		if a.Judge != "" {
			check = append(slices.Clone(check), a.Judge)
		}
		if out.Warnings, err = d.unservedModels(ctx, check); err != nil {
			return nil, out, err
		}
		final := a.Name
		if a.RenameTo != "" {
			final = a.RenameTo
		}
		verb := "create"
		if cur != nil {
			verb = "update"
		}
		out.done = done{DryRun: a.DryRun, Action: fmt.Sprintf("%s combo %s: %s", verb, final, strings.Join(a.Models, " → ")), Result: a}
		if a.Strategy != "" {
			out.Action += " (strategy " + a.Strategy + ")"
		}
		if a.Judge != "" {
			out.Action += " (judge " + a.Judge + ")"
		}

		err = d.change("combo_upsert", a, a.DryRun, func() error {
			if a.RenameTo != "" {
				// held across the rename so a maintain run cannot see the new name without its state
				unlock, err := lockState(d.StateDir, false)
				if err != nil {
					return err
				}
				defer unlock()
			}
			body := map[string]any{"name": final, "models": a.Models}
			method, path := http.MethodPost, "/api/combos"
			if cur != nil {
				method, path = http.MethodPut, "/api/combos/"+url.PathEscape(cur.ID)
			}
			var saved combo
			if err := d.Router.Do(ctx, method, path, body, &saved); err != nil {
				return err
			}
			out.Result = saved
			if a.RenameTo != "" {
				if err := d.renameState(a.Name, final); err != nil {
					return err
				}
			}
			if a.Strategy == "" && a.Judge == "" && a.RenameTo == "" {
				return nil
			}
			return d.setComboStrategy(ctx, a.Name, final, a.Strategy, a.Judge)
		})
		return nil, out, err
	})

	addTool(s, &mcp.Tool{
		Name:        "combo_delete",
		Description: "Delete a combo. Clients that request it by name will fail afterwards. Use dry_run=true first.",
		Annotations: changing(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a comboDeleteArgs) (*mcp.CallToolResult, done, error) {
		list, err := d.combos(ctx)
		if err != nil {
			return nil, done{}, err
		}
		cur := findCombo(list, a.Name)
		if cur == nil {
			return nil, done{}, fmt.Errorf("combo %q not found", a.Name)
		}
		out := done{DryRun: a.DryRun, Action: "delete combo " + a.Name, Result: cur}
		err = d.change("combo_delete", a, a.DryRun, func() error {
			if err := d.Router.Do(ctx, http.MethodDelete, "/api/combos/"+url.PathEscape(cur.ID), nil, nil); err != nil {
				return err
			}
			return d.setComboStrategy(ctx, a.Name, "", "", "") // drop its strategy so a future combo of that name starts clean
		})
		return nil, out, err
	})
}

func validateCombo(a comboUpsertArgs) error {
	if !comboNameRe.MatchString(a.Name) {
		return fmt.Errorf("invalid combo name %q: letters, digits, . _ - only", a.Name)
	}
	if a.RenameTo != "" && !comboNameRe.MatchString(a.RenameTo) {
		return fmt.Errorf("invalid rename_to %q", a.RenameTo)
	}
	if a.Strategy != "" && !slices.Contains(strategies, a.Strategy) {
		return fmt.Errorf("strategy must be one of %s", strings.Join(strategies, ", "))
	}
	if len(a.Models) == 0 {
		return errors.New("models is required")
	}
	seen := map[string]bool{}
	for _, m := range a.Models {
		if strings.TrimSpace(m) == "" || seen[m] {
			return fmt.Errorf("models must be non-empty and unique, got %q", m)
		}
		if m == a.Name || m == a.RenameTo {
			return errors.New("a combo cannot contain itself")
		}
		seen[m] = true
	}
	return nil
}

// unservedModels lists entries 9router does not serve now (typo, disabled
// model, inactive provider). Not an error: a provider may be added later.
func (d Deps) unservedModels(ctx context.Context, models []string) ([]string, error) {
	served, err := d.activeModels(ctx)
	if err != nil {
		return nil, err
	}
	live := map[string]bool{}
	for _, m := range served {
		live[m.ID] = true
	}
	var warn []string
	for _, m := range models {
		if !live[m] {
			warn = append(warn, m+" is not served by 9router right now (check model_search / active_models)")
		}
	}
	return warn, nil
}

// setComboStrategy writes settings.comboStrategies (strategy, fusion judge),
// moving the entry on rename (newName "" drops it). It writes nothing when
// there is nothing to change.
func (d Deps) setComboStrategy(ctx context.Context, oldName, newName, strategy, judge string) error {
	rt, err := d.routing(ctx)
	if err != nil {
		return err
	}
	all := rt.ComboStrategies
	if all == nil {
		all = map[string]map[string]any{}
	}
	entry, had := all[oldName]
	if !had && strategy == "" && judge == "" {
		return nil
	}
	delete(all, oldName)
	if entry == nil {
		entry = map[string]any{}
	}
	if strategy != "" {
		entry["fallbackStrategy"] = strategy
	}
	if judge != "" {
		entry["judgeModel"] = judge
	}
	if len(entry) > 0 && newName != "" {
		all[newName] = entry
	}
	return d.Router.Do(ctx, http.MethodPatch, "/api/settings", map[string]any{"comboStrategies": all}, nil)
}
