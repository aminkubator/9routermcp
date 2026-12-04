package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"9routermcp/internal/router"
)

// The UI must see and keep edits made in 9router since the last maintain run.
func TestComboStateFoldsOutsideEdits(t *testing.T) {
	h := newHarness(t, Deps{})
	// y was added in the dashboard after the last run; b is pruned; d was dropped
	h.fake.combos = []map[string]any{
		{"id": "1", "name": "C", "models": []string{"a", "c", "y"}},
		{"id": "2", "name": "New", "models": []string{"n"}},
		{"id": "3", "name": "Valid-All", "models": []string{"a"}},
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, stateFile), []byte(`{"C":{"full":["a","b","c"],"applied":["a","c"],"dropped":["d"]}}`), 0o600)
	d := Deps{Router: router.New(h.fakeURL, "tok"), StateDir: dir}
	ctx := context.Background()

	got, err := d.ComboStates(ctx, []string{"C"})
	want := []ComboState{
		{Name: "C", Current: []string{"a", "c", "y"}, Full: []string{"a", "b", "c", "y"}, Dropped: []string{"d"}, Agent: true, AgentEnv: true},
		{Name: "New", Current: []string{"n"}, Full: []string{"n"}, Dropped: []string{}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ComboStates = %+v, %v", got, err)
	}

	for name, full := range map[string][]string{"unknown": {"a", "x"}, "duplicate": {"a", "a"}, "empty": {}} {
		if d.SetComboFull(ctx, "C", full) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if d.SetComboFull(ctx, "Valid-All", []string{"a"}) == nil || d.SetComboFull(ctx, "Gone", []string{"a"}) == nil {
		t.Error("generated or missing combo accepted")
	}
	// drop a (live in 9router), restore d, keep the dashboard's y
	if err := d.SetComboFull(ctx, "C", []string{"y", "b", "c", "d"}); err != nil {
		t.Fatal(err)
	}
	if err := d.SetComboFull(ctx, "New", []string{"n"}); err != nil {
		t.Fatalf("combo created after the last run: %v", err)
	}
	st, _ := d.readState()
	// the next maintain run must keep this as is: applied equals the combo in 9router
	if c := st["C"]; !slices.Equal(c.Full, []string{"y", "b", "c", "d"}) || !slices.Equal(c.Dropped, []string{"a"}) ||
		mergeState(c, []string{"a", "c", "y"}) != c {
		t.Errorf("state = %+v", c)
	}

	if d.SetComboAgent(ctx, "C", false, []string{"C"}) == nil {
		t.Error("agent combo from -agent-combos switched off")
	}
	if err := d.SetComboAgent(ctx, "New", true, nil); err != nil {
		t.Fatal(err)
	}
	if st, _ := d.readState(); !st["New"].Agent || !slices.Equal(st["C"].Full, []string{"y", "b", "c", "d"}) {
		t.Errorf("agent flag: %+v %+v", st["New"], st["C"])
	}

	unlock, err := lockState(dir, true) // maintain-combos running
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := d.SetComboFull(ctx, "C", []string{"a"}); !errors.Is(err, ErrBusy) {
		t.Errorf("edit during a maintain run: %v", err)
	}
}

// A dry run reports the change and writes nothing; a real run records lastrun
// and history. The agent flag set in the UI works like -agent-combos.
func TestMaintainDryRunAndRecords(t *testing.T) {
	h := newHarness(t, Deps{})
	h.fake.combos = []map[string]any{{"id": "x", "name": "x", "models": []string{"cc/claude-opus-5", "cc/notool"}}}
	dir := t.TempDir()
	state := `{"x":{"full":["cc/claude-opus-5","cc/notool"],"applied":["cc/claude-opus-5","cc/notool"],"agent":true}}`
	os.WriteFile(filepath.Join(dir, stateFile), []byte(state), 0o600)
	d := Deps{Router: router.New(h.fakeURL, "tok"), StateDir: dir}
	ctx := context.Background()

	var p Progress
	rep, err := d.MaintainCombos(ctx, MaintainOpts{DryRun: true, Progress: &p})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rep.Changed["x"], []string{"cc/claude-opus-5", "openrouter/x-ai/grok-4"}) ||
		!slices.Equal(rep.Before["x"], []string{"cc/claude-opus-5", "cc/notool"}) {
		t.Fatalf("dry run report = %+v", rep)
	}
	if p.Done.Load() == 0 || p.Done.Load() != p.Total.Load() {
		t.Errorf("progress %d/%d", p.Done.Load(), p.Total.Load())
	}
	b, _ := os.ReadFile(filepath.Join(dir, stateFile))
	files, _ := os.ReadDir(dir)
	w := strings.Join(h.fake.writes(), "\n")
	if strings.Contains(w, "/api/combos") || strings.Contains(w, "/api/settings") || string(b) != state || len(files) != 2 { // combos.json + combos.lock
		t.Fatalf("dry run wrote: %v, %d files, state %s", h.fake.writes(), len(files), b)
	}

	for range 2 {
		if _, err := d.MaintainCombos(ctx, MaintainOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	var last LastRun
	var hist []LastCheck
	b, _ = os.ReadFile(filepath.Join(dir, lastRunFile))
	json.Unmarshal(b, &last)
	b, _ = os.ReadFile(filepath.Join(dir, historyFile))
	json.Unmarshal(b, &hist)
	if last.Finished.IsZero() || last.Tested == 0 || len(hist) != 2 || hist[1].Working["cc"] == 0 {
		t.Fatalf("lastrun = %+v, history = %+v", last, hist)
	}
}

// A run that stops in the middle of its saves must leave combos.json matching
// what 9router got; otherwise the next run takes its own pruning for user edits
// and drops the pruned models for good.
func TestMaintainStopsMidSave(t *testing.T) {
	h := newHarness(t, Deps{})
	h.fake.combos = []map[string]any{
		{"id": "id-a", "name": "a", "models": []string{"cc/claude-opus-5", "bad/x"}},
		{"id": "id-fail", "name": "z", "models": []string{"cc/claude-sonnet-5", "bad/y"}},
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, stateFile), []byte(`{"a":{"full":["cc/claude-opus-5","bad/x"],"applied":["cc/claude-opus-5","bad/x"]}}`), 0o600)
	d := Deps{Router: router.New(h.fakeURL, "tok"), StateDir: dir}
	if _, err := d.MaintainCombos(context.Background(), MaintainOpts{}); err == nil {
		t.Fatal("the failing save must fail the run")
	}
	st, _ := d.readState()
	a := st["a"]
	if a == nil || !slices.Equal(a.Applied, []string{"cc/claude-opus-5"}) {
		t.Fatalf("state after the saved combo = %+v", a)
	}
	if next := mergeState(a, []string{"cc/claude-opus-5"}); len(next.Dropped) != 0 || !slices.Contains(next.Full, "bad/x") {
		t.Errorf("pruned model taken for a user edit: %+v", next)
	}
}
