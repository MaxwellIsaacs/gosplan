package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/events"
)

func TestDurabilityOpenSynchronousFull(t *testing.T) {
	s := newTestStore(t)
	var n int
	if err := s.DB().QueryRow("PRAGMA synchronous").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("synchronous = %d, want 2 (FULL)", n)
	}
	var mode string
	if err := s.DB().QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Errorf("journal_mode = %q, want wal", mode)
	}
}

func TestDurabilityOpenRefusesSynchronousNormal(t *testing.T) {
	old := dsnFor
	t.Cleanup(func() { dsnFor = old })
	dsnFor = func(path string) string {
		return strings.Replace(writerDSN(path), "synchronous(FULL)", "synchronous(NORMAL)", 1)
	}
	s, err := Open(filepath.Join(t.TempDir(), "gosplan.db"))
	if err == nil {
		s.Close()
		t.Fatal("Open succeeded with synchronous(NORMAL)")
	}
	if !strings.Contains(err.Error(), "synchronous is 1, want 2 (FULL)") {
		t.Fatalf("Open error = %v", err)
	}
}

// countLogIO wraps openLog and readLog with counters for the test.
func countLogIO(t *testing.T) (opens, reads *int) {
	t.Helper()
	oldOpen, oldRead := openLog, readLog
	t.Cleanup(func() { openLog, readLog = oldOpen, oldRead })
	opens, reads = new(int), new(int)
	openLog = func(path, run string) (*events.Log, error) { *opens++; return oldOpen(path, run) }
	readLog = func(path string) ([]events.Event, error) { *reads++; return oldRead(path) }
	return opens, reads
}

// addRows inserts k outbox launch rows for run (no task_state chain to
// keep valid).
func addRows(t *testing.T, s *Store, run string, k int) {
	t.Helper()
	err := s.Immediate(context.Background(), func(tx *sql.Tx) error {
		for i := 0; i < k; i++ {
			if err := AppendEvent(tx, time.Now(), run, "1.a", events.Launch, map[string]any{"i": i}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// checkLog asserts the file holds every outbox row of run exactly once, in
// id order, with seq 1..n, and that no row is left unflushed.
func checkLog(t *testing.T, s *Store, run, path string) {
	t.Helper()
	evs, err := events.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	rows, err := s.DB().Query(`SELECT id FROM events WHERE run_id = ? ORDER BY id`, run)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(evs) != len(ids) {
		t.Fatalf("log has %d events, outbox has %d rows", len(evs), len(ids))
	}
	for i, ev := range evs {
		if ev.Seq != int64(i+1) {
			t.Errorf("event %d has seq %d", i, ev.Seq)
		}
		var d struct {
			EID int64 `json:"eid"`
		}
		if err := json.Unmarshal(ev.Data, &d); err != nil {
			t.Fatal(err)
		}
		if d.EID != ids[i] {
			t.Errorf("event %d has eid %d, want %d", i, d.EID, ids[i])
		}
	}
	var unflushed int
	if err := s.DB().QueryRow(`SELECT count(*) FROM events WHERE run_id = ? AND flushed = 0`, run).Scan(&unflushed); err != nil {
		t.Fatal(err)
	}
	if unflushed != 0 {
		t.Errorf("%d rows unflushed", unflushed)
	}
}

func flush(t *testing.T, s *Store, run, path string, want int) {
	t.Helper()
	n, err := s.FlushEvents(context.Background(), run, path)
	if err != nil {
		t.Fatal(err)
	}
	if n != want {
		t.Errorf("FlushEvents = %d, want %d", n, want)
	}
}

func TestDurabilityFlushReadsLogOnce(t *testing.T) {
	opens, reads := countLogIO(t)
	s := newTestStore(t)
	storeSeedTask(t, s, "r1", "1.a", "pending")
	path := filepath.Join(t.TempDir(), "events.jsonl")

	flush(t, s, "r1", path, 1)
	addRows(t, s, "r1", 3)
	flush(t, s, "r1", path, 3)
	addRows(t, s, "r1", 2)
	flush(t, s, "r1", path, 2)

	if *opens != 1 || *reads != 1 {
		t.Errorf("opens = %d, reads = %d; want 1 and 1", *opens, *reads)
	}
	checkLog(t, s, "r1", path)
}

func TestDurabilityFlushReopensReplacedLog(t *testing.T) {
	opens, reads := countLogIO(t)
	s := newTestStore(t)
	storeSeedTask(t, s, "r1", "1.a", "pending")
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")

	addRows(t, s, "r1", 2)
	flush(t, s, "r1", path, 3)

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "events.jsonl.new")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}

	addRows(t, s, "r1", 2)
	flush(t, s, "r1", path, 2)
	if *opens != 2 || *reads != 2 {
		t.Errorf("opens = %d, reads = %d after replace; want 2 and 2", *opens, *reads)
	}
	addRows(t, s, "r1", 1)
	flush(t, s, "r1", path, 1)
	if *opens != 2 || *reads != 2 {
		t.Errorf("opens = %d, reads = %d; want 2 and 2", *opens, *reads)
	}
	checkLog(t, s, "r1", path)
}

func TestDurabilityFlushReopensTruncatedLog(t *testing.T) {
	opens, _ := countLogIO(t)
	s := newTestStore(t)
	storeSeedTask(t, s, "r1", "1.a", "pending")
	path := filepath.Join(t.TempDir(), "events.jsonl")

	flush(t, s, "r1", path, 1)
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	// The row the file lost was already marked: it is not re-appended (the
	// truncation is tampering the resume check catches), but the next rows
	// go into a re-opened log with seq from 1.
	addRows(t, s, "r1", 2)
	flush(t, s, "r1", path, 2)
	if *opens != 2 {
		t.Errorf("opens = %d, want 2", *opens)
	}
	evs, err := events.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || evs[0].Seq != 1 || evs[1].Seq != 2 {
		t.Errorf("log after truncation = %+v", evs)
	}
}

// A row that is in the file but not marked (the mark after its append
// failed) is marked by the next flush, not appended again.
func TestDurabilityFlushSkipsAppendedUnmarkedRow(t *testing.T) {
	opens, reads := countLogIO(t)
	s := newTestStore(t)
	storeSeedTask(t, s, "r1", "1.a", "pending")
	path := filepath.Join(t.TempDir(), "events.jsonl")

	addRows(t, s, "r1", 2)
	flush(t, s, "r1", path, 3)
	var last int64
	if err := s.DB().QueryRow(`SELECT max(id) FROM events WHERE run_id = 'r1'`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`UPDATE events SET flushed = 0 WHERE id = ?`, last); err != nil {
		t.Fatal(err)
	}
	addRows(t, s, "r1", 1)
	flush(t, s, "r1", path, 1)
	if *opens != 1 || *reads != 1 {
		t.Errorf("opens = %d, reads = %d; want 1 and 1", *opens, *reads)
	}
	checkLog(t, s, "r1", path)
}

func TestDurabilityCloseClosesCachedLog(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "gosplan.db"))
	if err != nil {
		t.Fatal(err)
	}
	storeSeedTask(t, s, "r1", "1.a", "pending")
	path := filepath.Join(t.TempDir(), "events.jsonl")
	flush(t, s, "r1", path, 1)
	c := s.logs[logKey{"r1", path}]
	if c == nil {
		t.Fatal("no cached log after flush")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.log.Close(); err == nil {
		t.Error("second Close of the cached log succeeded: Store.Close left it open")
	}
	if len(s.logs) != 0 {
		t.Errorf("%d logs still cached", len(s.logs))
	}
}

// A log made unwritable after it was cached must fail the next flush, as it
// did when every flush re-opened the file.
func TestDurabilityFlushNoticesUnwritableLog(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file modes")
	}
	s := newTestStore(t)
	storeSeedTask(t, s, "r1", "1.a", "pending")
	path := filepath.Join(t.TempDir(), "events.jsonl")
	flush(t, s, "r1", path, 1)
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	addRows(t, s, "r1", 1)
	if _, err := s.FlushEvents(context.Background(), "r1", path); err == nil {
		t.Error("flush to a read-only log succeeded")
	}
}
