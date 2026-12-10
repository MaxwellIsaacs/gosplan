package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An answer applied while the run was live (answers/<task>.json with an
// id) is not an earlier answer for a continuation: unblock on the ended run
// says "recorded", as for a first answer. One written by unblock on the
// ended run (no id) is still "replaced".
func TestStaminaUnblockEndedAfterLiveAnswer(t *testing.T) {
	for _, c := range []struct {
		name, earlier, want string
	}{
		{"live answer", `{"id":"20261210T010000.000000000Z-1.a-0000abcd","task":"1.a","run":"` + liveRun + `","answer":"use 8080","forced":false}`, "gosplan unblock: recorded for 1.a in run " + liveRun},
		{"ended-run answer", `{"task":"1.a","run":"` + liveRun + `","answer":"use 8080","forced":false}`, "gosplan unblock: replaced the earlier answer for 1.a in run " + liveRun},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newLiveFix(t, "halted")
			p := filepath.Join(f.dir, "runs", liveRun, "answers", "1.a.json")
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(c.earlier), 0o600); err != nil {
				t.Fatal(err)
			}
			code, out, errOut := f.unblock(t, "--task", "1.a", "--answer", "the host is db.internal")
			if code != exitPass || !strings.Contains(out, c.want) {
				t.Fatalf("exit %d, stdout %q (want %q), stderr %q", code, out, c.want, errOut)
			}
		})
	}
}
