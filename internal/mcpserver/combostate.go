package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// ErrBusy: maintain-combos holds the state lock.
var ErrBusy = errors.New("maintain-combos is running; try again in a minute")

// ComboState is one maintained combo as the web UI shows it.
type ComboState struct {
	Name     string   `json:"name"`
	Current  []string `json:"current"`             // members in 9router now
	Full     []string `json:"full"`                // every remembered member, in order
	Dropped  []string `json:"dropped"`             // removed by the user: never auto-added
	Agent    bool     `json:"agent,omitempty"`     // members must pass a tool call
	AgentEnv bool     `json:"agent_env,omitempty"` // agent by -agent-combos: not switchable in the UI
	Context  int      `json:"context,omitempty"`   // window 9router reports for the combo (its smallest member)
}

func (d Deps) readState() (map[string]*comboState, error) {
	state := map[string]*comboState{}
	if err := readJSON(filepath.Join(d.StateDir, stateFile), &state); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return state, nil
}

// ComboStates lists the combos maintain-combos keeps (not the generated Valid-*),
// with edits made in 9router since its last run folded in, as that run will.
func (d Deps) ComboStates(ctx context.Context, envAgents []string) ([]ComboState, error) {
	var (
		wg     sync.WaitGroup
		list   []combo
		served []servedModel
		err    error
	)
	wg.Go(func() { list, err = d.combos(ctx) })
	wg.Go(func() { served, _ = d.activeModels(ctx) }) // only for the context column
	wg.Wait()
	if err != nil {
		return nil, err
	}
	state, err := d.readState()
	if err != nil {
		return nil, err
	}
	window := map[string]int{}
	for _, m := range served {
		window[m.ID] = m.ContextLength
	}
	out := []ComboState{}
	for _, c := range list {
		if strings.HasPrefix(c.Name, autoPrefix) {
			continue
		}
		st := mergeState(state[c.Name], c.Models)
		env := slices.Contains(envAgents, c.Name)
		out = append(out, ComboState{Name: c.Name, Current: c.Models, Full: st.Full,
			Dropped: append([]string{}, st.Dropped...), Agent: env || st.Agent, AgentEnv: env, Context: window[c.Name]})
	}
	return out, nil
}

// SetComboFull replaces a combo's remembered member list: reorder, drop (the
// model moves to dropped) or restore from dropped. Only models the state
// already knows are accepted. maintain-combos applies it on its next run.
func (d Deps) SetComboFull(ctx context.Context, name string, full []string) error {
	return d.editState(ctx, name, "ui_combo_state", map[string]any{"name": name, "full": full}, func(st *comboState) error {
		known := append(slices.Clone(st.Full), st.Dropped...)
		if len(full) == 0 {
			return errors.New("a combo needs at least one model")
		}
		for i, m := range full {
			if !slices.Contains(known, m) {
				return fmt.Errorf("unknown model %q: only reorder, drop or restore members", m)
			}
			if slices.Contains(full[:i], m) {
				return fmt.Errorf("model %q listed twice", m)
			}
		}
		st.Dropped = slices.DeleteFunc(known, func(m string) bool { return slices.Contains(full, m) })
		st.Full = slices.Clone(full)
		return nil
	})
}

// SetComboAgent marks a combo as an agent combo (members must pass a tool
// call; strong models of missing providers are added) from the next run on.
// Combos in -agent-combos (envAgents) stay agent combos.
func (d Deps) SetComboAgent(ctx context.Context, name string, agent bool, envAgents []string) error {
	if !agent && slices.Contains(envAgents, name) {
		return fmt.Errorf("combo %q is an agent combo by -agent-combos (NINEROUTERMCP_AGENT_COMBOS): change it there", name)
	}
	return d.editState(ctx, name, "ui_combo_agent", map[string]any{"name": name, "agent": agent}, func(st *comboState) error {
		st.Agent = agent
		return nil
	})
}

// renameState moves a renamed combo's state (pruned and dropped models) to its
// new name; the caller holds the state lock.
func (d Deps) renameState(from, to string) error {
	state, err := d.readState()
	if err != nil || state[from] == nil {
		return err
	}
	state[to] = state[from]
	delete(state, from)
	return writeJSON(filepath.Join(d.StateDir, stateFile), state)
}

// editState changes one combo's state under the lock shared with maintain-combos.
func (d Deps) editState(ctx context.Context, name, tool string, params any, edit func(*comboState) error) error {
	unlock, err := lockState(d.StateDir, false)
	if err != nil {
		return err
	}
	defer unlock()
	list, err := d.combos(ctx)
	if err != nil {
		return err
	}
	c := findCombo(list, name)
	if c == nil || strings.HasPrefix(name, autoPrefix) {
		return fmt.Errorf("no maintained combo %q", name)
	}
	state, err := d.readState()
	if err != nil {
		return err
	}
	// fold in edits made in 9router since the last run, so this save does not undo them
	st := mergeState(state[name], c.Models)
	if err := edit(st); err != nil {
		return err
	}
	state[name] = st
	return d.change(tool, params, false, func() error {
		return writeJSON(filepath.Join(d.StateDir, stateFile), state)
	})
}
