package mcpserver

// MaintainCombos keeps every combo limited to models that work right now,
// without losing the ones that fail only for a while (quota, cooldown).
// A state file remembers, per combo, the full member list and the list last
// written. Edits made elsewhere (dashboard, combo_upsert) are folded in by
// diffing the combo against what was last written.
//
// Combos named "Valid-*" are generated instead: Valid-All holds every served
// model that works, Valid-<provider alias> those of one provider (created once
// a provider has 2 working models). They are rewritten each run, so new
// providers show up without any setup.
//
// Agent combos (agentCombos) also need a real tool call from every member,
// and gain the strong tool-capable models of providers they do not have yet.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"9routermcp/internal/audit"
)

const (
	autoPrefix    = "Valid-"
	stateFile     = "combos.json"
	lastCheckFile = "lastcheck.json"
)

// lastCheck is what model_counts reads: tested and working served models per provider.
type lastCheck struct {
	CheckedAt string         `json:"checked_at"`
	Tested    map[string]int `json:"tested"` // 0 = provider added after the check, not "all failing"
	Working   map[string]int `json:"working"`
}

type comboState struct {
	Full    []string `json:"full"`              // every member, working or not, in the user's order
	Applied []string `json:"applied"`           // what MaintainCombos last wrote
	Dropped []string `json:"dropped,omitempty"` // removed by the user: never auto-added again
}

// MaintainReport says what one run did.
type MaintainReport struct {
	Tested  int
	Failed  []failedModel
	Changed map[string][]string // combo -> new model list
	Empty   []string            // combos left unchanged: none of their models works
}

func (d Deps) MaintainCombos(ctx context.Context, agentCombos []string) (MaintainReport, error) {
	var rep MaintainReport
	statePath := filepath.Join(d.StateDir, stateFile)
	state := map[string]*comboState{}
	b, err := os.ReadFile(statePath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return rep, err
	}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &state); err != nil {
			return rep, fmt.Errorf("%s: %w", statePath, err)
		}
	}
	list, err := d.combos(ctx)
	if err != nil {
		return rep, err
	}

	served, err := d.activeModels(ctx)
	if err != nil {
		return rep, err
	}
	isServed := map[string]bool{}
	smallCtx := map[string]bool{} // too small a window to run an agent
	var all []string
	for _, m := range served {
		if m.OwnedBy != "combo" {
			isServed[m.ID] = true
			smallCtx[m.ID] = m.ContextLength > 0 && m.ContextLength < minAgentContext
			all = append(all, m.ID)
		}
	}

	next := map[string]*comboState{} // combos deleted elsewhere drop out
	for _, c := range list {
		if strings.HasPrefix(c.Name, autoPrefix) {
			continue
		}
		st := mergeState(state[c.Name], c.Models)
		next[c.Name] = st
		for _, m := range st.Full {
			if !slices.Contains(all, m) {
				all = append(all, m)
			}
		}
	}
	res := d.checkModels(ctx, all, d.pingModel)
	if ctx.Err() != nil {
		return rep, ctx.Err() // a cut-short check would wrongly empty combos
	}
	rep.Tested, rep.Failed, rep.Changed = res.Tested, res.Failed, map[string][]string{}
	ok := working(res)
	last := lastCheck{CheckedAt: time.Now().UTC().Format(time.RFC3339), Tested: map[string]int{}, Working: map[string]int{}}
	for m := range isServed {
		alias, _, _ := splitModel(m)
		last.Tested[alias]++
	}
	for m := range ok {
		if isServed[m] {
			alias, _, _ := splitModel(m)
			last.Working[alias]++
		}
	}
	if err := writeJSON(filepath.Join(d.StateDir, lastCheckFile), last); err != nil {
		return rep, err
	}

	// agent combos: members must call tools; strong models of new providers join
	toolOK := map[string]bool{}
	adds := map[string][]string{}
	var toTest []string
	for _, name := range agentCombos {
		st := next[name]
		if st == nil {
			continue
		}
		have := map[string]bool{}
		for _, m := range st.Full {
			alias, _, _ := splitModel(m)
			have[alias] = true
			if ok[m] && !smallCtx[m] {
				toTest = append(toTest, m)
			}
		}
		for _, alias := range slices.Sorted(maps.Keys(res.Working)) {
			for _, m := range res.Working[alias] {
				if !have[alias] && isServed[m] && !smallCtx[m] && strongName(m) && !slices.Contains(st.Dropped, m) {
					adds[name] = append(adds[name], m)
					toTest = append(toTest, m)
				}
			}
		}
	}
	if len(toTest) > 0 {
		slices.Sort(toTest)
		t := d.checkModels(ctx, slices.Compact(toTest), d.toolModel)
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		toolOK = working(t)
		rep.Failed = append(rep.Failed, t.Failed...)
	}
	for name, l := range adds {
		for _, m := range l {
			if toolOK[m] {
				next[name].Full = append(next[name].Full, m)
			}
		}
	}
	isAgent := func(name string) bool { return slices.Contains(agentCombos, name) }

	for _, c := range list {
		st := next[c.Name]
		if st == nil {
			continue // generated combo, handled below
		}
		want := slices.DeleteFunc(slices.Clone(st.Full), func(m string) bool { return !ok[m] || isAgent(c.Name) && !toolOK[m] })
		switch {
		case len(want) == 0:
			rep.Empty = append(rep.Empty, c.Name)
		case !slices.Equal(want, c.Models):
			if err := d.saveCombo(ctx, &c, c.Name, want); err != nil {
				return rep, err
			}
			st.Applied = want
			rep.Changed[c.Name] = want
		}
	}
	if err := writeJSON(statePath, next); err != nil {
		return rep, err
	}

	for name, want := range generated(res.Working, isServed) {
		cur := findCombo(list, name)
		if (cur == nil && len(want) < 2) || (cur != nil && slices.Equal(want, cur.Models)) {
			continue
		}
		if err := d.saveCombo(ctx, cur, name, want); err != nil {
			return rep, err
		}
		rep.Changed[name] = want
	}
	return rep, nil
}

func working(r modelCheckOut) map[string]bool {
	ok := map[string]bool{}
	for _, l := range r.Working {
		for _, m := range l {
			ok[m] = true
		}
	}
	return ok
}

// minAgentContext is the smallest window an agent combo member may have: Hermes
// Agent refuses less, and 9router reports a combo's window as its smallest member's.
const minAgentContext = 64000

var (
	paramsRe = regexp.MustCompile(`(?:^|[^a-z0-9.])(\d+(?:\.\d+)?)b(?:[^a-z]|$)`)
	weakRe   = regexp.MustCompile(`(?:^|[^a-z])(?:mini|nano|tiny|lite|small|search|embed\w*|guard|ocr|vision|tts|whisper|image\w*)(?:[^a-z]|$)`)
)

// strongName guesses from the id whether a model can drive an agent:
// no small-model words and, when the size is in the name, at least 70B.
// shortcut: name heuristic only, models without size in the name count as strong;
// the tool test still has to pass. Upgrade to a capability list if it lets junk in.
func strongName(id string) bool {
	id = strings.ToLower(id)
	if weakRe.MatchString(id) {
		return false
	}
	for _, m := range paramsRe.FindAllStringSubmatch(id, -1) {
		if n, _ := strconv.ParseFloat(m[1], 64); n >= 70 {
			return true
		}
	}
	return !paramsRe.MatchString(id)
}

// generated builds the Valid-* combos from the working served models.
func generated(working map[string][]string, served map[string]bool) map[string][]string {
	out := map[string][]string{}
	var all []string
	aliases := slices.Sorted(maps.Keys(working))
	for _, alias := range aliases {
		var l []string
		for _, m := range working[alias] {
			if served[m] { // skips nested combo names that combos reference
				l = append(l, m)
			}
		}
		if len(l) > 0 && comboNameRe.MatchString(autoPrefix+alias) {
			out[autoPrefix+alias] = l
		}
		all = append(all, l...)
	}
	if len(all) > 0 {
		out[autoPrefix+"All"] = all
	}
	return out
}

// saveCombo updates cur, or creates the combo (round-robin) when cur is nil.
func (d Deps) saveCombo(ctx context.Context, cur *combo, name string, models []string) error {
	body := map[string]any{"name": name, "models": models}
	var err error
	if cur != nil {
		err = d.Router.Do(ctx, http.MethodPut, "/api/combos/"+url.PathEscape(cur.ID), body, nil)
	} else if err = d.Router.Do(ctx, http.MethodPost, "/api/combos", body, nil); err == nil {
		err = d.setComboStrategy(ctx, name, name, "round-robin", "")
	}
	_ = d.Audit.Log(audit.Entry{Tool: "maintain_combos", Params: body, OK: err == nil, Message: errMsg(err)})
	if err != nil {
		return fmt.Errorf("combo %s: %w", name, err)
	}
	return nil
}

// mergeState folds outside edits into the remembered full list: members added
// since the last write join it, members removed since then leave it, and the
// edited order wins: a model pruned meanwhile goes back in front of the member
// that followed it, so it cannot jump ahead of models the user moved up.
func mergeState(st *comboState, current []string) *comboState {
	if st == nil {
		return &comboState{Full: slices.Clone(current), Applied: slices.Clone(current)}
	}
	if slices.Equal(st.Applied, current) {
		return st
	}
	removed := func(m string) bool { return slices.Contains(st.Applied, m) && !slices.Contains(current, m) }
	dropped := slices.Clone(st.Dropped)
	for _, m := range st.Full {
		if removed(m) && !slices.Contains(dropped, m) {
			dropped = append(dropped, m)
		}
	}
	dropped = slices.DeleteFunc(dropped, func(m string) bool { return slices.Contains(current, m) })
	full := slices.Clone(current)
	for i, m := range st.Full {
		if removed(m) || slices.Contains(full, m) {
			continue
		}
		pos := len(full)
		for _, next := range st.Full[i+1:] {
			if slices.Contains(current, next) {
				pos = slices.Index(full, next)
				break
			}
		}
		full = slices.Insert(full, pos, m)
	}
	return &comboState{Full: full, Applied: slices.Clone(current), Dropped: dropped}
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func errMsg(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
