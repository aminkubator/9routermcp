package mcpserver

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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
		{Name: "C", Current: []string{"a", "c", "y"}, Full: []string{"a", "b", "c", "y"}, Dropped: []string{"d"}, Agent: true},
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

	unlock, err := lockState(dir, true) // maintain-combos running
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := d.SetComboFull(ctx, "C", []string{"a"}); !errors.Is(err, ErrBusy) {
		t.Errorf("edit during a maintain run: %v", err)
	}
}
