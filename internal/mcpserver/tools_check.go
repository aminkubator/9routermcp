package mcpserver

// model_check: test many models at once so combos only hold models that
// really answer. Providers run in parallel, at most perProvider tests per
// provider at a time (free tiers rate-limit bursts). A failed test can put the model or
// its connection in 9router's cooldown, just like real traffic would.

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type modelCheckArgs struct {
	Provider string   `json:"provider,omitempty" jsonschema:"check served models of providers whose alias contains this text"`
	Query    string   `json:"query,omitempty" jsonschema:"check only served model ids containing this text"`
	Combo    string   `json:"combo,omitempty" jsonschema:"check the models of this combo"`
	Models   []string `json:"models,omitempty" jsonschema:"check exactly these model ids"`
	Tools    bool     `json:"tools,omitempty" jsonschema:"also require a real tool call (models for agents); costs one more request per working model"`
}

type failedModel struct {
	Model  string `json:"model"`
	Status int    `json:"status,omitempty"`
	Error  string `json:"error"`
}

type modelCheckOut struct {
	Tested  int                 `json:"tested"`
	Working map[string][]string `json:"working" jsonschema:"provider alias -> model ids that answered; safe to put in a combo"`
	Failed  []failedModel       `json:"failed"`
}

const perProvider = 4

func byModel(x, y failedModel) int { return strings.Compare(x.Model, y.Model) }

func addCheckTools(s *mcp.Server, d Deps) {
	addTool(s, &mcp.Tool{
		Name: "model_check",
		Description: "Test many models with tiny real requests (uses a little quota each) and report which work. " +
			"Without models/combo it checks every served model matching provider/query. Use the working list to build combos. " +
			"tools=true also requires a real tool call: use it to pick models for agent combos.",
		Annotations: probing(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a modelCheckArgs) (*mcp.CallToolResult, modelCheckOut, error) {
		ids, err := d.modelsToCheck(ctx, a)
		if err != nil {
			return nil, modelCheckOut{}, err
		}
		// no timeout retry here: the client's tool timeout (ZeroClaw: 120 s) would cut the answer off
		out := runChecks(ctx, ids, d.pingModel, perProvider, &Progress{})
		if a.Tools {
			t := runChecks(ctx, slices.Concat(slices.Collect(maps.Values(out.Working))...), d.toolModel, perProvider, &Progress{})
			out.Working = t.Working
			out.Failed = slices.Concat(out.Failed, t.Failed)
			slices.SortFunc(out.Failed, byModel)
		}
		return nil, out, nil
	})
}

func (d Deps) modelsToCheck(ctx context.Context, a modelCheckArgs) ([]string, error) {
	if len(a.Models) > 0 {
		return a.Models, nil
	}
	if a.Combo != "" {
		list, err := d.combos(ctx)
		if err != nil {
			return nil, err
		}
		c := findCombo(list, a.Combo)
		if c == nil {
			return nil, fmt.Errorf("combo %q not found", a.Combo)
		}
		return c.Models, nil
	}
	served, err := d.activeModels(ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, m := range served {
		if m.OwnedBy != "combo" && has(m.OwnedBy, a.Provider) && has(m.ID, a.Query) {
			ids = append(ids, m.ID)
		}
	}
	return ids, nil
}

// probe tests one model: status and error stay zero when it works.
type probe func(ctx context.Context, id string) (status int, err string)

// checkModels tests ids, then retries 9router's test timeouts one at a time per
// provider: a slow backend (e.g. a local shim) times out under parallel load only.
// Used by the hourly run, which has time for it.
func (d Deps) checkModels(ctx context.Context, ids []string, test probe, p *Progress) modelCheckOut {
	if p == nil {
		p = &Progress{}
	}
	p.Total.Add(int64(len(ids)))
	out := runChecks(ctx, ids, test, perProvider, p)
	var slow []string
	out.Failed = slices.DeleteFunc(out.Failed, func(f failedModel) bool {
		if strings.Contains(f.Error, "aborted due to timeout") {
			slow = append(slow, f.Model)
			return true
		}
		return false
	})
	if len(slow) > 0 {
		p.Total.Add(int64(len(slow)))
		r := runChecks(ctx, slow, test, 1, p)
		for alias, l := range r.Working {
			out.Working[alias] = append(out.Working[alias], l...)
			slices.Sort(out.Working[alias])
		}
		out.Failed = append(out.Failed, r.Failed...)
		slices.SortFunc(out.Failed, byModel)
	}
	return out
}

// runChecks tests ids; p counts finished tests.
func runChecks(ctx context.Context, ids []string, test probe, perAlias int, p *Progress) modelCheckOut {
	byAlias := map[string][]string{}
	for _, id := range ids {
		alias, _, _ := splitModel(id) // a combo name has no slash and becomes its own group
		byAlias[alias] = append(byAlias[alias], id)
	}
	out := modelCheckOut{Working: map[string][]string{}, Failed: []failedModel{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for alias, list := range byAlias {
		sem := make(chan struct{}, perAlias)
		for _, id := range list {
			wg.Go(func() {
				sem <- struct{}{}
				defer func() { <-sem }()
				status, msg := test(ctx, id)
				p.Done.Add(1)
				mu.Lock()
				defer mu.Unlock()
				out.Tested++
				if msg == "" {
					out.Working[alias] = append(out.Working[alias], id)
				} else {
					out.Failed = append(out.Failed, failedModel{id, status, clip(msg, 200)})
				}
			})
		}
	}
	wg.Wait()
	for _, l := range out.Working {
		slices.Sort(l)
	}
	slices.SortFunc(out.Failed, byModel)
	return out
}

// pingModel uses 9router's own model test (a tiny chat request).
func (d Deps) pingModel(ctx context.Context, id string) (int, string) {
	var r struct {
		OK     bool   `json:"ok"`
		Status int    `json:"status"`
		Error  string `json:"error"`
	}
	if err := d.Router.Do(ctx, http.MethodPost, "/api/models/test", map[string]string{"model": id, "kind": "llm"}, &r); err != nil {
		return 0, err.Error()
	}
	if !r.OK && r.Error == "" {
		r.Error = "test failed"
	}
	if r.OK {
		return 0, ""
	}
	return r.Status, r.Error
}

// toolProbe asks for a file read the model can only do through the tool.
var toolProbe = map[string]any{
	"stream":   false,
	"messages": []map[string]string{{"role": "user", "content": "Read the file /etc/hostname and tell me what it says."}},
	"tools": []map[string]any{{"type": "function", "function": map[string]any{
		"name":        "read_file",
		"description": "Read a text file from the local disk",
		"parameters": map[string]any{"type": "object", "required": []string{"path"},
			"properties": map[string]any{"path": map[string]string{"type": "string"}}},
	}}},
}

// toolModel passes when the model answers with a read_file tool call.
func (d Deps) toolModel(ctx context.Context, id string) (int, string) {
	body := maps.Clone(toolProbe)
	body["model"] = id
	var r struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					Function struct {
						Name string `json:"name"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := d.Router.Do(ctx, http.MethodPost, "/v1/chat/completions", body, &r); err != nil {
		return 0, "tool test: " + err.Error()
	}
	for _, c := range r.Choices {
		for _, t := range c.Message.ToolCalls {
			if t.Function.Name == "read_file" {
				return 0, ""
			}
		}
	}
	return 0, "tool test: answered without calling the tool"
}

// clip flattens s to one line of at most n runes.
func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
