package reconcile

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
)

// With a clock that moves between any two reads (a slow poll), the answer
// park still ends before the run does: answerTick and answerPending read
// the clock once per poll. With two reads a deadline could pass between
// them, and the run ended with the park open (a begin with no end).
func TestAnswerParkEndsWithASkewingClock(t *testing.T) {
	for i := 0; i < 5; i++ {
		h := newHarness(t, task("1.a", 1), task("2.a", 2, "1.a"))
		h.cfg.Night = nightWait(time.Second)
		// A clock that moves only when read, 100ms a read: the deadline is
		// crossed by some read inside a poll, rarely answerTick's own.
		base := time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC)
		var reads atomic.Int64
		h.cfg.Now = func() time.Time { return base.Add(time.Duration(reads.Add(1)) * 100 * time.Millisecond) }
		h.l.script = func(string, int) step { return blockStep("which port?") }
		o := h.runOutcome()
		if o.Status != core.RunHalted || !strings.HasPrefix(o.Reason, "not passed: 1.a (blocked), 2.a (abandoned)") {
			t.Fatalf("run %d: outcome %+v", i, o)
		}
		b, e := answerParks(t, h, "1.a", "begin"), answerParks(t, h, "1.a", "end")
		if len(b) != 1 || len(e) != 1 {
			t.Fatalf("run %d: answer park begin/end %d/%d, want 1/1 (the park must end before the run does)", i, len(b), len(e))
		}
	}
}
