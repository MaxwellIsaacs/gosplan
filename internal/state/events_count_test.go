package state

import (
	"context"
	"path/filepath"
	"testing"
)

// CountEvents counts by run and type, on a store opened read-only.
func TestCountEventsByRunAndTypeReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gosplan.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ins := func(run, typ string) {
		t.Helper()
		if _, err := s.DB().Exec(`INSERT INTO events (run_id, task_id, type, data_json, ts) VALUES (?, '1.a', ?, '{}', '2026-12-10T01:00:00Z')`, run, typ); err != nil {
			t.Fatal(err)
		}
	}
	ins("r1", "answer")
	ins("r1", "answer")
	ins("r1", "park")
	ins("r2", "answer")
	s.Close()

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	for _, c := range []struct {
		run, typ string
		want     int
	}{{"r1", "answer", 2}, {"r1", "park", 1}, {"r2", "answer", 1}, {"r3", "answer", 0}, {"r2", "park", 0}} {
		n, err := ro.CountEvents(context.Background(), c.run, c.typ)
		if err != nil {
			t.Fatalf("%s %s: %v", c.run, c.typ, err)
		}
		if n != c.want {
			t.Errorf("CountEvents(%s, %s) = %d, want %d", c.run, c.typ, n, c.want)
		}
	}
}
