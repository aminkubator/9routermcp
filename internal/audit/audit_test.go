package audit

import (
	"path/filepath"
	"testing"
)

func TestTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	if l, err := Tail(path, 10); err != nil || len(l) != 0 {
		t.Fatalf("missing file: %v %v", l, err)
	}
	lg, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"a", "b", "c"} {
		_ = lg.Log(Entry{Tool: tool, OK: true})
	}
	lg.Close()
	l, err := Tail(path, 2)
	if err != nil || len(l) != 2 || l[0].Tool != "c" || l[1].Tool != "b" {
		t.Fatalf("tail = %+v, %v", l, err)
	}
}
