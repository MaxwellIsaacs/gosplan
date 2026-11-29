package state

import (
	"context"
	"fmt"
)

// RunsByStatus returns the project's runs in the given status, oldest first.
func (s *Store) RunsByStatus(ctx context.Context, project, status string) ([]RunRow, error) {
	rows, err := s.writer.QueryContext(ctx, `SELECT r.id FROM runs r WHERE r.project = ? AND r.status = ?
		ORDER BY julianday(r.started_at), r.id`, project, status)
	if err != nil {
		return nil, fmt.Errorf("state: runs by status: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("state: runs by status: %w", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []RunRow
	for _, id := range ids {
		rr, err := s.GetRun(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, rr)
	}
	return out, nil
}
