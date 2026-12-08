package verify

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
)

// RunGates unsandboxed with a cap: the log tag names the log files, a gate
// over its cap is timed out, a failing gate is its exit code.
func TestRunGatesCapAndTag(t *testing.T) {
	f := newFixture(t, "[verify]\ntest = \"true\"\n", map[string]string{"ok.txt": "x"})
	cmds := []Command{
		{Name: "test", Shell: "test -f ok.txt", Timeout: time.Minute},
		{Name: "slow", Shell: "sleep 5", Timeout: 300 * time.Millisecond},
		{Name: "lint", Shell: "exit 3", Timeout: time.Minute},
	}
	logs := filepath.Join(t.TempDir(), "logs")
	res, err := RunGates(context.Background(), gitx.Repo{Dir: f.dir}, f.base, cmds, logs, GateOptions{
		Cap: func(d time.Duration) time.Duration { return d }, LogTag: "abcdef123456-2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 3 || res[0].ExitCode != 0 || res[0].TimedOut || !res[1].TimedOut || res[1].Duration > 4*time.Second || res[2].ExitCode != 3 {
		t.Fatalf("results = %+v", res)
	}
	for i, n := range []string{"test", "slow", "lint"} {
		want := filepath.Join(logs, "abcdef123456-2."+n+".log")
		if res[i].Log != want {
			t.Errorf("log %q, want %q", res[i].Log, want)
		}
		if _, err := os.Stat(want); err != nil {
			t.Errorf("%v", err)
		}
	}
}

// RunBaseGates is RunGates with no options: the "base" tag and MeasureCap
// (a gate slower than its timeout is measured, not killed).
func TestRunGatesBaseUnchanged(t *testing.T) {
	f := newFixture(t, "[verify]\ntest = \"true\"\n", nil)
	logs := t.TempDir()
	res, err := RunBaseGates(context.Background(), gitx.Repo{Dir: f.dir}, f.base,
		[]Command{{Name: "test", Shell: "sleep 1", Timeout: 700 * time.Millisecond}}, logs)
	if err != nil {
		t.Fatal(err)
	}
	if res[0].ExitCode != 0 || res[0].TimedOut || res[0].Cached || res[0].Log != filepath.Join(logs, "base.test.log") {
		t.Fatalf("result = %+v", res[0])
	}
	if _, err := RunBaseGates(context.Background(), gitx.Repo{Dir: f.dir}, "HEAD", nil, logs); err == nil || !strings.HasPrefix(err.Error(), "base gates:") {
		t.Errorf("a short ref: err = %v, want a base gates error", err)
	}
}

// With a cache dir a green run is written to the verify cache under
// verify's key, and a second green call runs nothing; a red run is not
// cached; verify reads the gate's entry as a hit.
func TestRunGatesCache(t *testing.T) {
	f := newFixture(t, "[verify]\ntest = \"true\"\n", nil)
	counter := filepath.Join(t.TempDir(), "count")
	cmds := []Command{{Name: "test", Shell: "echo x >> '" + counter + "'", Timeout: time.Minute}}
	cache := t.TempDir()
	o := GateOptions{CacheDir: cache, LogTag: "t"}
	for i := 0; i < 2; i++ {
		res, err := RunGates(context.Background(), gitx.Repo{Dir: f.dir}, f.base, cmds, t.TempDir(), o)
		if err != nil {
			t.Fatal(err)
		}
		if res[0].ExitCode != 0 || res[0].Cached != (i == 1) {
			t.Fatalf("call %d: %+v", i+1, res[0])
		}
	}
	if b, _ := os.ReadFile(counter); strings.Count(string(b), "x") != 1 {
		t.Fatalf("the gate ran %d times, want 1 (second call cached)", strings.Count(string(b), "x"))
	}

	red := []Command{{Name: "test", Shell: "echo y >> '" + counter + "'; exit 1", Timeout: time.Minute}}
	for i := 0; i < 2; i++ {
		res, err := RunGates(context.Background(), gitx.Repo{Dir: f.dir}, f.base, red, t.TempDir(), o)
		if err != nil || res[0].ExitCode != 1 || res[0].Cached {
			t.Fatalf("red call %d: %+v %v", i+1, res, err)
		}
	}
	if b, _ := os.ReadFile(counter); strings.Count(string(b), "y") != 2 {
		t.Fatalf("a red run was cached")
	}

	// verify of a head with the same tree (no scope) hits the gate's entry.
	write(t, f.dir, "new.txt", "n")
	f.commit("work")
	head := f.head()
	cfg, err := LoadConfig(gitx.Repo{Dir: f.dir}, f.base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RunGates(context.Background(), gitx.Repo{Dir: f.dir}, head, cfg.Commands(), t.TempDir(), o); err != nil {
		t.Fatal(err)
	}
	v, err := Run(context.Background(), Options{Repo: f.repo, Task: "1.a", Base: f.base, Head: head,
		CacheDir: cache, LogDir: t.TempDir(), WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if !v.CacheHit || !v.Passed() {
		t.Errorf("verify after a green gate run of the same tree: hit=%v result=%s %v", v.CacheHit, v.Result, v.FailedGates)
	}
}
