package resources

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestQuantileNearestRank(t *testing.T) {
	v := []int64{10, 3, 7, 1, 9, 2, 8, 4, 6, 5}
	orig := append([]int64(nil), v...)
	for _, c := range []struct {
		q    float64
		want int64
	}{{0.9, 9}, {0.7, 7}, {1.0, 10}, {0, 1}, {-1, 1}, {2, 10}, {0.1, 1}, {0.11, 2}} {
		if got, ok := Quantile(v, c.q); !ok || got != c.want {
			t.Errorf("Quantile(%v)=%d,%v want %d", c.q, got, ok, c.want)
		}
	}
	if !reflect.DeepEqual(v, orig) {
		t.Errorf("caller's slice reordered: %v", v)
	}
	if got, _ := Quantile([]int64{5, 1, 9}, 0.5); got != 5 {
		t.Errorf("0.5 of 3 = %d, want the 2nd (5)", got)
	}
	for _, q := range []float64{-1, 0, 0.3, 1, 5} {
		if got, ok := Quantile([]int64{42}, q); !ok || got != 42 {
			t.Errorf("one value, q=%v: %d,%v", q, got, ok)
		}
	}
	if _, ok := Quantile(nil, 0.5); ok {
		t.Error("no values must give false")
	}
}

func TestPeaksRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "dir", PeaksFile)
	if recs, err := ReadPeaks(path); recs != nil || err != nil {
		t.Fatalf("missing file: %v, %v", recs, err)
	}
	a := Peak{Schema: PeakSchema, TS: "2026-12-10T00:00:00Z", Gate: "cmd:test", CmdSHA256: CmdSHA256("x"),
		ExitCode: 1, TimedOut: false, DurationMS: 1500, PeakBytes: 1 << 30, Source: "rusage", LowerBound: true}
	b := Peak{Schema: PeakSchema, TS: "2026-12-10T00:00:01Z", Gate: "cmd:custom[0]", CmdSHA256: CmdSHA256("y"),
		ExitCode: -1, TimedOut: true, DurationMS: 9, PeakBytes: 7, Source: "cgroup"}
	if err := AppendPeaks(path, a, b); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Dir(path)); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("parent dir: %v %v", st, err)
	}
	raw, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 lines, got %q", raw)
	}
	for _, key := range []string{"schema", "ts", "gate", "cmd_sha256", "exit_code", "timed_out", "duration_ms", "peak_bytes", "source", "lower_bound"} {
		if !strings.Contains(lines[0], `"`+key+`":`) {
			t.Errorf("line lacks key %s: %s", key, lines[0])
		}
	}
	// a line of another schema and a torn last line
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"schema":"other/v1","gate":"cmd:x"}` + "\n" + `{"schema":"gosplan.peak/v1","ga`)
	f.Close()
	got, err := ReadPeaks(path)
	if err != nil || !reflect.DeepEqual(got, []Peak{a, b}) {
		t.Fatalf("read: %v %v", got, err)
	}
}

func TestCmdSHA256(t *testing.T) {
	// printf 'go test ./...' | sha256sum
	const want = "1bb497e3e13a1105cf24e3359fa3ef75de08b66ff8a2839cd7f9ea97824d9eb3"
	if got := CmdSHA256("go test ./..."); got != want {
		t.Errorf("got %s", got)
	}
}
