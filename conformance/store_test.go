// PROTECTED (OPERATION_CONFORMANCE). Max reviews every change to this file
// by hand. Later operations must not edit, weaken, skip or delete any test
// in conformance/ to make it pass: the red tests are the target.
//
// store_test.go: RED BY DESIGN. The SQLite state of OPERATION_DYNAMO/spec.md
// §5, read through the sqlite3 CLI (the DDL is the documented contract).
package conformance

import (
	"bufio"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestStoreWALAndSchema: nr.db is WAL, user_version 1, exactly the 8 tables,
// and every outbox row is flushed after the run.
// Clause: OPERATION_DYNAMO/spec.md#DY-SQLITE-WAL
func TestStoreWALAndSchema(t *testing.T) {
	f := newRunFix(t, "1.a -> 2.a", nil)
	mustExit(t, "nr run", f.runNR(), 0)
	db := f.db()
	if m := sql(t, db, "PRAGMA journal_mode;"); m != "wal" {
		t.Fatalf("journal_mode: want wal, got %q", m)
	}
	if v := sql(t, db, "PRAGMA user_version;"); v != "1" {
		t.Fatalf("user_version: want 1, got %q", v)
	}
	tables := sql(t, db, "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name;")
	want := "attempts\nevents\nleases\nruns\nspecs\ntask_deps\ntasks\nwindow_observations"
	if tables != want {
		t.Fatalf("tables: want\n%s\ngot\n%s", want, tables)
	}
	if n := sql(t, db, "SELECT count(*) FROM events WHERE flushed = 0;"); n != "0" {
		t.Fatalf("%s outbox events left unflushed after the run", n)
	}
	if s := sql(t, db, "SELECT group_concat(id||'='||status, ' ') FROM (SELECT id, status FROM tasks ORDER BY id);"); s != "1.a=passed 2.a=passed" {
		t.Fatalf("tasks table: got %q", s)
	}
	if n := sql(t, db, "SELECT count(*) FROM leases;"); n != "0" {
		t.Fatalf("%s leases left after a finished run", n)
	}
}

// TestStoreBeginImmediateBusy: while another process holds the write lock,
// `nr run` fails with SQLITE_BUSY and writes nothing; `nr status` still reads.
// Clause: OPERATION_DYNAMO/spec.md#DY-SQLITE-IMMEDIATE
func TestStoreBeginImmediateBusy(t *testing.T) {
	f := newRunFix(t, "1.a", nil)
	mustExit(t, "nr run (first run)", f.runNR(), 0)
	db := f.db()
	before := sql(t, db, "SELECT count(*) FROM runs;")

	lock := exec.Command(sqlite3Bin(t), db)
	stdin, err := lock.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, _ := lock.StdoutPipe()
	if err := lock.Start(); err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_, _ = io.WriteString(stdin, "ROLLBACK;\n.quit\n")
			stdin.Close()
			_ = lock.Wait()
		}
	}
	t.Cleanup(release)
	_, _ = io.WriteString(stdin, "BEGIN IMMEDIATE;\nSELECT 'locked';\n")
	got := make(chan string, 1)
	go func() {
		l, _ := bufio.NewReader(stdout).ReadString('\n')
		got <- strings.TrimSpace(l)
	}()
	select {
	case l := <-got:
		if l != "locked" {
			t.Fatalf("sqlite3 holder: want 'locked', got %q", l)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("sqlite3 holder never took the write lock")
	}

	if res := nr(t, f.project, f.env(), "status", "--state-dir", f.state, "--json"); res.code != 0 {
		t.Fatalf("nr status (read-only) must work while a writer holds the lock: %s", res)
	}
	res := run(t, 90*time.Second, f.project, f.env(), append([]string{nrBin}, f.args()...)...)
	if res.timedOut || res.code == 0 {
		t.Fatalf("second writer: want a non-zero exit within 90s, got %s", res)
	}
	if !regexp.MustCompile(`(?i)busy|locked`).MatchString(res.stderr) {
		t.Fatalf("second writer: stderr must report SQLITE_BUSY / database is locked, got %s", res)
	}
	release()
	if after := sql(t, db, "SELECT count(*) FROM runs;"); after != before {
		t.Fatalf("busy run left a partial write: runs %s -> %s", before, after)
	}
}
