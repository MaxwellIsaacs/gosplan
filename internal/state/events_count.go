package state

import (
	"context"
	"fmt"
)

// CountEvents returns how many events of type typ the run has in the events
// table. It only reads, so it works on a store opened with OpenReadOnly.
func (s *Store) CountEvents(ctx context.Context, run, typ string) (int, error) {
	var n int
	if err := s.writer.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM events WHERE run_id = ? AND type = ?`, run, typ).Scan(&n); err != nil {
		return 0, fmt.Errorf("state: count %s events: %w", typ, err)
	}
	return n, nil
}
