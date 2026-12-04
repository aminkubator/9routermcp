package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ErrBusy: maintain-combos holds the state lock.
var ErrBusy = errors.New("maintain-combos is running; try again in a minute")

// ComboState is one maintained combo as the web UI shows it.
type ComboState struct {
	Name    string   `json:"name"`
	Current []string `json:"current"`         // members in 9router now
	Full    []string `json:"full"`            // every remembered member, in order
	Dropped []string `json:"dropped"`         // removed by the user: never auto-added
	Agent   bool     `json:"agent,omitempty"` // members must pass a tool call
}

func (d Deps) readState() (map[string]*comboState, error) {
	state := map[string]*comboState{}
	b, err := os.ReadFile(filepath.Join(d.StateDir, stateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return state, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &state)
	}
	return state, err
}

// ComboStates lists the combos maintain-combos keeps (not the generated Valid-*),
// with edits made in 9router since its last run folded in, as that run will.
func (d Deps) ComboStates(ctx context.Context, agentCombos []string) ([]ComboState, error) {
	list, err := d.combos(ctx)
	if err != nil {
		return nil, err
	}
	state, err := d.readState()
	if err != nil {
		return nil, err
	}
	out := []ComboState{}
	for _, c := range list {
		if strings.HasPrefix(c.Name, autoPrefix) {
			continue
		}
		st := mergeState(state[c.Name], c.Models)
		out = append(out, ComboState{Name: c.Name, Current: c.Models, Full: st.Full,
			Dropped: append([]string{}, st.Dropped...), Agent: slices.Contains(agentCombos, c.Name)})
	}
	return out, nil
}

// SetComboFull replaces a combo's remembered member list: reorder, drop (the
// model moves to dropped) or restore from dropped. Only models the state
// already knows are accepted. maintain-combos applies it on its next run.
func (d Deps) SetComboFull(ctx context.Context, name string, full []string) error {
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
	state[name] = st
	return d.change("ui_combo_state", map[string]any{"name": name, "full": full}, false, func() error {
		return writeJSON(filepath.Join(d.StateDir, stateFile), state)
	})
}
