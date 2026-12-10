package state

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/MaxwellIsaacs/gosplan/internal/events"
)

// ParkEvent is one `park` event of a run, as stored.
type ParkEvent struct {
	Seq  int64 // the events row id
	Task string
	TS   string // the stored ts, verbatim
	Data events.ParkData
}

// ParkEvents returns the run's `park` events in id order. It only reads, so
// it works on a store opened with OpenReadOnly.
func (s *Store) ParkEvents(ctx context.Context, run string) ([]ParkEvent, error) {
	rows, err := s.writer.QueryContext(ctx,
		`SELECT id, task_id, ts, data_json FROM events WHERE run_id = ? AND type = ? ORDER BY id`, run, string(events.Park))
	if err != nil {
		return nil, fmt.Errorf("state: park events: %w", err)
	}
	defer rows.Close()
	var out []ParkEvent
	for rows.Next() {
		var e ParkEvent
		var raw string
		if err := rows.Scan(&e.Seq, &e.Task, &e.TS, &raw); err != nil {
			return nil, fmt.Errorf("state: park events: %w", err)
		}
		if err := json.Unmarshal([]byte(raw), &e.Data); err != nil {
			return nil, fmt.Errorf("state: park event %d: %w", e.Seq, err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// OpenParks is, per kind and task, the newest begin that no end of that kind
// and task follows. An earlier begin with no end (its orchestrator died) is
// replaced by the newer one, not listed twice. The result is in event order.
func OpenParks(evs []ParkEvent) []ParkEvent {
	type key struct{ kind, task string }
	open := map[key]ParkEvent{}
	for _, e := range evs {
		k := key{e.Data.Kind, e.Task}
		switch e.Data.State {
		case events.ParkBegin:
			open[k] = e
		case events.ParkEnd:
			delete(open, k)
		}
	}
	out := make([]ParkEvent, 0, len(open))
	for _, e := range evs {
		if o, ok := open[key{e.Data.Kind, e.Task}]; ok && o.Seq == e.Seq {
			out = append(out, e)
		}
	}
	return out
}
