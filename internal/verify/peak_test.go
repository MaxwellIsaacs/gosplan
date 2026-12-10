package verify

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
	"github.com/MaxwellIsaacs/gosplan/internal/resources"
	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
)

// lockedBuf is a stderr writer a test can read.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func captureNotes(t *testing.T) *lockedBuf {
	t.Helper()
	b := &lockedBuf{}
	old := peakStderr
	peakStderr = b
	t.Cleanup(func() { peakStderr = old })
	return b
}

func peakEnv() []string { return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.TempDir()} }

func readPeaksOf(t *testing.T, dir string) []resources.Peak {
	t.Helper()
	recs, err := resources.ReadPeaks(filepath.Join(dir, resources.PeaksFile))
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

const peakHold = `x=$(head -c 67108864 /dev/zero | tr -c a a); sleep 1`

func TestPeakRecordedUnsandboxed(t *testing.T) {
	notes := captureNotes(t)
	dir := t.TempDir()
	out := logPathFor(dir, "1.a", "test")
	r := runCommand(context.Background(), dir, peakEnv(), peakHold, time.Minute, out, nil)
	if r.ExitCode != 0 {
		t.Fatalf("outcome %+v", r)
	}
	recs := readPeaksOf(t, dir)
	if len(recs) != 1 {
		t.Fatalf("records: %+v", recs)
	}
	p := recs[0]
	if p.Source != "rusage" || !p.LowerBound || p.PeakBytes < 48<<20 || p.DurationMS < 1000 ||
		p.CmdSHA256 != resources.CmdSHA256(peakHold) || p.Gate != "cmd:test" || p.Schema != resources.PeakSchema || p.TimedOut || p.ExitCode != 0 {
		t.Errorf("record %+v", p)
	}
	if notes.String() != "" {
		t.Errorf("unexpected note %q", notes.String())
	}
	if st, err := os.Stat(filepath.Join(dir, resources.PeaksFile)); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("mode: %v %v", st, err)
	}
}

func TestPeakFailedAndTimedOut(t *testing.T) {
	dir := t.TempDir()
	runCommand(context.Background(), dir, peakEnv(), "exit 3", time.Minute, logPathFor(dir, "1.a", "lint"), nil)
	runCommand(context.Background(), dir, peakEnv(), "sleep 30", 300*time.Millisecond, logPathFor(dir, "1.a", "build"), nil)
	recs := readPeaksOf(t, dir)
	if len(recs) != 2 {
		t.Fatalf("records: %+v", recs)
	}
	if recs[0].Gate != "cmd:lint" || recs[0].ExitCode != 3 || recs[0].TimedOut {
		t.Errorf("failed: %+v", recs[0])
	}
	if recs[1].Gate != "cmd:build" || recs[1].ExitCode != -1 || !recs[1].TimedOut {
		t.Errorf("timed out: %+v", recs[1])
	}
}

func TestPeakNotRun(t *testing.T) {
	dir := t.TempDir()
	r := runCommand(context.Background(), filepath.Join(dir, "no-such-dir"), peakEnv(), "true", time.Minute, logPathFor(dir, "1.a", "test"), nil)
	if r.Err == nil {
		t.Fatalf("want Err, got %+v", r)
	}
	tmpl := &sandbox.Profile{Bwrap: "/nonexistent/bwrap"}
	r = runCommandIn(context.Background(), tmpl, dir, peakEnv(), "true", time.Minute, logPathFor(dir, "1.a", "lint"), nil)
	if r.SandboxErr == nil {
		t.Fatalf("want SandboxErr, got %+v", r)
	}
	if recs := readPeaksOf(t, dir); len(recs) != 0 {
		t.Errorf("records for commands that did not run: %+v", recs)
	}
}

func TestPeakInterruptedLeavesNoLine(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	r := runCommand(ctx, dir, peakEnv(), "sleep 30", time.Minute, logPathFor(dir, "1.a", "test"), nil)
	if !r.Interrupted {
		t.Fatalf("outcome %+v", r)
	}
	if recs := readPeaksOf(t, dir); len(recs) != 0 {
		t.Errorf("records: %+v", recs)
	}
}

func TestPeakGateName(t *testing.T) {
	for in, want := range map[string]string{
		"1.a.test.log":            "cmd:test",
		"1.a.custom_0_.log":       "cmd:custom[0]",
		"base.build.log":          "cmd:build",
		"0123456789ab-2.lint.log": "cmd:lint",
		"custom_12_":              "cmd:custom_12_",
		"/x/y/2.b.custom_10_.log": "cmd:custom[10]",
	} {
		if got := gateFromLog(in); got != want {
			t.Errorf("gateFromLog(%q) = %q, want %q", in, got, want)
		}
	}
	cfg := Config{}
	cfg.Verify.Test, cfg.Verify.Lint, cfg.Verify.Build = "a", "b", "c"
	cfg.Verify.Custom = []string{"d", "e", "f", "g", "h", "i", "j", "k", "l", "m", "n"}
	for _, c := range cfg.Commands() {
		if got := gateFromLog(logPathFor("/d", "1.a", c.Name)); got != "cmd:"+c.Name {
			t.Errorf("%s: derived %q", c.Name, got)
		}
	}
}

func TestPeakRunGatesNamesGates(t *testing.T) {
	f := newFixture(t, "[verify]\ntest = \"true\"\n", nil)
	cmds := []Command{
		{Name: "test", Shell: "true", Timeout: time.Minute},
		{Name: "custom[0]", Shell: "echo hi", Timeout: time.Minute},
	}
	o := GateOptions{CacheDir: t.TempDir(), LogTag: "t"}
	logs := t.TempDir()
	if _, err := RunGates(context.Background(), gitx.Repo{Dir: f.dir}, f.base, cmds, logs, o); err != nil {
		t.Fatal(err)
	}
	recs := readPeaksOf(t, logs)
	if len(recs) != 2 || recs[0].Gate != "cmd:test" || recs[1].Gate != "cmd:custom[0]" ||
		recs[0].CmdSHA256 != resources.CmdSHA256("true") || recs[1].CmdSHA256 != resources.CmdSHA256("echo hi") {
		t.Fatalf("records: %+v", recs)
	}
	logs2 := t.TempDir()
	res, err := RunGates(context.Background(), gitx.Repo{Dir: f.dir}, f.base, cmds, logs2, o)
	if err != nil || !res[0].Cached {
		t.Fatalf("second call should be a cache hit: %+v %v", res, err)
	}
	if recs := readPeaksOf(t, logs2); len(recs) != 0 {
		t.Errorf("cache hit left records: %+v", recs)
	}
}

func TestPeakUnwritable(t *testing.T) {
	run := func(blocked bool) (cmdOutcome, string, []resources.Peak) {
		notes := captureNotes(t)
		dir := t.TempDir()
		if blocked {
			if err := os.Mkdir(filepath.Join(dir, resources.PeaksFile), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		r := runCommand(context.Background(), dir, peakEnv(), "exit 2", time.Minute, logPathFor(dir, "1.a", "test"), nil)
		r.Duration = 0
		recs, _ := resources.ReadPeaks(filepath.Join(dir, resources.PeaksFile))
		return r, notes.String(), recs
	}
	want, n, recs := run(false)
	if n != "" || len(recs) != 1 {
		t.Fatalf("control: note %q records %v", n, recs)
	}
	got, n, recs := run(true)
	if got != want {
		t.Errorf("outcome changed: %+v vs %+v", got, want)
	}
	if len(recs) != 0 || strings.Count(n, "\n") != 1 || !strings.HasPrefix(n, "gosplan: peak memory of cmd:test not recorded: ") {
		t.Errorf("note %q records %v", n, recs)
	}
}

func fakeCgroup(t *testing.T, pid int, procLine string, peak string) {
	t.Helper()
	proc, cg := t.TempDir(), t.TempDir()
	oldP, oldC := procRoot, cgroupRoot
	procRoot, cgroupRoot = proc, cg
	t.Cleanup(func() { procRoot, cgroupRoot = oldP, oldC })
	if procLine != "" {
		d := filepath.Join(proc, itoa(pid))
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "cgroup"), []byte("12:cpu:/ignored\n"+procLine+"\n"), 0o644)
	}
	if peak != "" {
		d := filepath.Join(cg, "user.slice/app.slice/gosplan-x.scope")
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "memory.peak"), []byte(peak), 0o644)
		d = filepath.Join(cg, "user.slice/orchestrator.service")
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "memory.peak"), []byte("999\n"), 0o644)
	}
}

func itoa(i int) string {
	return strings.TrimSpace(strings.Join([]string{string(rune('0' + i%10))}, ""))
}

func peakFor(t *testing.T, cg *cgroupSampler) (resources.Peak, string) {
	t.Helper()
	notes := captureNotes(t)
	cmd := exec_true(t)
	dir := t.TempDir()
	recordPeak("cmd:test", "true", cmdOutcome{Duration: time.Second}, cmd, cg, filepath.Join(dir, resources.PeaksFile))
	recs := readPeaksOf(t, dir)
	if len(recs) != 1 {
		t.Fatalf("records %v", recs)
	}
	return recs[0], notes.String()
}

func TestPeakCgroup(t *testing.T) {
	// pid 7 is a single digit so itoa above is exact.
	fakeCgroup(t, 7, "0::/user.slice/app.slice/gosplan-x.scope", "123456789\n")
	cg := &cgroupSampler{pid: 7, unit: "gosplan-x"}
	cg.sample()
	p, note := peakFor(t, cg)
	if p.Source != "cgroup" || p.LowerBound || p.PeakBytes != 123456789 || note != "" {
		t.Errorf("cgroup record %+v note %q", p, note)
	}
	// memory.peak grows; the final read keeps the largest.
	os.WriteFile(filepath.Join(cgroupRoot, "user.slice/app.slice/gosplan-x.scope/memory.peak"), []byte("200000000\n"), 0o644)
	if v, err := cg.final(); err != nil || v != 200000000 {
		t.Errorf("final %d %v", v, err)
	}
	// a smaller later value never lowers the peak
	os.WriteFile(filepath.Join(cgroupRoot, "user.slice/app.slice/gosplan-x.scope/memory.peak"), []byte("5\n"), 0o644)
	if v, _ := cg.final(); v != 200000000 {
		t.Errorf("peak went down: %d", v)
	}

	// another unit's cgroup (the orchestrator's) is never used
	fakeCgroup(t, 7, "0::/user.slice/orchestrator.service", "1\n")
	cg = &cgroupSampler{pid: 7, unit: "gosplan-x"}
	cg.sample()
	p, note = peakFor(t, cg)
	if p.Source != "rusage" || !p.LowerBound || p.PeakBytes == 999 ||
		!strings.HasPrefix(note, "gosplan: peak memory of cmd:test: cgroup not readable (") || !strings.HasSuffix(note, "), recorded rusage\n") {
		t.Errorf("wrong unit: %+v note %q", p, note)
	}

	// no /proc/<pid>/cgroup
	fakeCgroup(t, 7, "", "")
	cg = &cgroupSampler{pid: 7, unit: "gosplan-x"}
	cg.sample()
	p, note = peakFor(t, cg)
	if p.Source != "rusage" || !p.LowerBound || !strings.Contains(note, "cgroup not readable (") {
		t.Errorf("missing proc: %+v note %q", p, note)
	}

	// no cgroup filesystem at all: the fallback, quietly
	fakeCgroup(t, 7, "0::/user.slice/app.slice/gosplan-x.scope", "")
	cgroupRoot = filepath.Join(cgroupRoot, "absent")
	cg = &cgroupSampler{pid: 7, unit: "gosplan-x"}
	cg.sample()
	p, note = peakFor(t, cg)
	if p.Source != "rusage" || !p.LowerBound || note != "" {
		t.Errorf("no cgroupfs: %+v note %q", p, note)
	}
}

func TestPeakScopeUnitName(t *testing.T) {
	if got := scopeUnit("gosplan-v", "/d/1.a.custom[0].log"); got != "gosplan-v-1.a.custom_0_.log" {
		t.Errorf("unit %q", got)
	}
}

// exec_true runs `true` and returns the waited command (for its ProcessState).
func exec_true(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd
}
