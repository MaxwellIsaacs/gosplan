package state

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/events"
)

func pe(seq int64, task, kind, st string) ParkEvent {
	return ParkEvent{Seq: seq, Task: task, TS: "t", Data: events.ParkData{Kind: kind, State: st}}
}

func seqs(evs []ParkEvent) []int64 {
	var out []int64
	for _, e := range evs {
		out = append(out, e.Seq)
	}
	return out
}

func TestOpenParks(t *testing.T) {
	b, e := events.ParkBegin, events.ParkEnd
	for _, c := range []struct {
		name string
		evs  []ParkEvent
		want []int64
	}{
		{"begin is open", []ParkEvent{pe(1, "", "disk", b)}, []int64{1}},
		{"begin, end is closed", []ParkEvent{pe(1, "", "disk", b), pe(2, "", "disk", e)}, nil},
		{"begin, begin: the newest, once", []ParkEvent{pe(1, "", "disk", b), pe(2, "", "disk", b)}, []int64{2}},
		{"begin, begin, end is closed", []ParkEvent{pe(1, "", "disk", b), pe(2, "", "disk", b), pe(3, "", "disk", e)}, nil},
		{"task and run level are separate", []ParkEvent{pe(1, "", "answer", b), pe(2, "1.a", "answer", b), pe(3, "1.a", "answer", e)}, []int64{1}},
		{"kinds are separate", []ParkEvent{pe(1, "", "disk", b), pe(2, "", "memory", b), pe(3, "", "disk", e)}, []int64{2}},
		{"reopened after an end", []ParkEvent{pe(1, "", "disk", b), pe(2, "", "disk", e), pe(3, "", "disk", b)}, []int64{3}},
		{"an end with no begin", []ParkEvent{pe(1, "", "disk", e)}, nil},
	} {
		got := seqs(OpenParks(c.evs))
		if len(got) != len(c.want) {
			t.Errorf("%s: open %v, want %v", c.name, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: open %v, want %v", c.name, got, c.want)
			}
		}
	}
}

func TestParkEventsReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gosplan.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ins := func(run, task, typ string, d any, ts string) {
		t.Helper()
		raw, _ := json.Marshal(d)
		if _, err := s.DB().Exec(`INSERT INTO events (run_id, task_id, type, data_json, ts) VALUES (?, ?, ?, ?, ?)`, run, task, typ, string(raw), ts); err != nil {
			t.Fatal(err)
		}
	}
	ins("r1", "", "park", events.ParkData{Kind: "disk", State: "begin", Reason: "low", RecheckSeconds: 2}, "2026-12-10T01:00:00.123456789Z")
	ins("r1", "", "run_started", map[string]any{}, "2026-12-10T01:00:01Z")
	ins("r2", "", "park", events.ParkData{Kind: "disk", State: "begin", Reason: "other run"}, "2026-12-10T01:00:02Z")
	ins("r1", "1.a", "park", events.ParkData{Kind: "answer", State: "begin", Reason: "q", Until: "2026-12-10T13:00:00Z", Rule: "default"}, "2026-12-10T01:00:03Z")
	s.Close()

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	evs, err := ro.ParkEvents(context.Background(), "r1")
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || evs[0].Seq >= evs[1].Seq {
		t.Fatalf("park events of r1 = %+v, want its two park rows in id order", evs)
	}
	if evs[0].TS != "2026-12-10T01:00:00.123456789Z" || evs[0].Data.Reason != "low" || evs[0].Data.RecheckSeconds != 2 || evs[0].Task != "" {
		t.Errorf("first = %+v", evs[0])
	}
	if evs[1].Task != "1.a" || evs[1].Data.Kind != "answer" || evs[1].Data.Until != "2026-12-10T13:00:00Z" || evs[1].Data.Rule != "default" {
		t.Errorf("second = %+v", evs[1])
	}
	if got := OpenParks(evs); len(got) != 2 {
		t.Errorf("open parks = %d, want 2", len(got))
	}
}
