package wsclone

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/wt"
)

func TestPrepare(t *testing.T) {
	f := newFixture(t)
	p := f.prepare(t, "1.a")
	if got := gitIn(t, p.Dir, "symbolic-ref", "--short", "HEAD"); got != p.Branch {
		t.Fatalf("workspace on %q", got)
	}
	if got := gitIn(t, p.Dir, "rev-parse", "HEAD"); got != f.base {
		t.Fatalf("workspace at %s", got)
	}
	if out := gitIn(t, p.Dir, "log", "--oneline"); !strings.Contains(out, "base") {
		t.Fatalf("log: %s", out)
	}
	if _, err := os.Stat(filepath.Join(p.Dir, "a.txt")); err != nil {
		t.Fatal(err)
	}
	if n := len(strings.Split(gitIn(t, f.project, "worktree", "list"), "\n")); n != 1 {
		t.Fatalf("project has %d worktrees", n)
	}
	if got := gitIn(t, f.project, "rev-parse", "refs/heads/"+p.Branch); got != f.base {
		t.Fatalf("project branch at %s", got)
	}
	proj2, base2 := newProject(t)
	root2 := realTemp(t)
	want, err := wt.Git{}.Prepare(context.Background(), core.PrepareRequest{
		Project: proj2, Run: "r1", Task: "1.a", BaseSHA: base2, Root: root2})
	if err != nil {
		t.Fatal(err)
	}
	if p.BaseSHA != f.base || want.BaseSHA != base2 || filepath.Base(p.Dir) != filepath.Base(want.Dir) || filepath.Dir(p.Dir) != filepath.Join(f.root, "r1") || filepath.Dir(want.Dir) != filepath.Join(root2, "r1") || p.Branch != want.Branch || p.Branch != "gosplan/r1/1.a" || p.Dir != filepath.Join(f.root, "r1", "1.a") {
		t.Fatalf("prepared %+v", p)
	}
	if _, err := os.Stat(filepath.Join(f.extract, "1.a", "base")); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareDepHeads(t *testing.T) {
	f := newFixture(t)
	mk := func(branch, file, content string) string {
		gitIn(t, f.project, "checkout", "-q", "-b", branch, f.base)
		writeFile(t, filepath.Join(f.project, file), content)
		gitIn(t, f.project, "add", file)
		gitIn(t, f.project, "commit", "-q", "-m", branch)
		return gitIn(t, f.project, "rev-parse", "HEAD")
	}
	h1 := mk("x1", "x.txt", "1\n")
	h2 := mk("x2", "y.txt", "2\n")
	c1 := mk("c1", "a.txt", "one\n")
	c2 := mk("c2", "a.txt", "two\n")
	gitIn(t, f.project, "checkout", "-q", "main")
	p := f.prepare(t, "2.a", h1, h2)
	wantBase, err := wt.Git{}.ComputeBase(context.Background(), f.project, f.base, []string{h1, h2})
	if err != nil || p.BaseSHA != wantBase {
		t.Fatalf("base %s want %s (%v)", p.BaseSHA, wantBase, err)
	}
	if got := gitIn(t, p.Dir, "rev-parse", "HEAD"); got != wantBase {
		t.Fatalf("workspace at %s", got)
	}
	_, err = f.w.Prepare(context.Background(), core.PrepareRequest{
		Project: f.project, Run: "r1", Task: "2.b", BaseSHA: f.base, DepHeads: []string{c1, c2}, Root: f.root})
	if !errors.Is(err, core.ErrMergeConflict) {
		t.Fatalf("want conflict, got %v", err)
	}
}

func TestPrepareTwiceScrubsHostile(t *testing.T) {
	f := newFixture(t)
	p := f.prepare(t, "1.a")
	hostDir := realTemp(t)
	mark := func(n string) string { return filepath.Join(hostDir, n) }
	cfg := "[core]\n\tfsmonitor = touch " + mark("fsm") + "\n[filter \"x\"]\n\tsmudge = touch " + mark("smudge") +
		"\n\tclean = touch " + mark("clean") + "\n"
	if err := os.WriteFile(filepath.Join(p.Dir, ".git", "config"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(p.Dir, ".git", "hooks-post-checkout"), "x")
	if err := os.MkdirAll(filepath.Join(p.Dir, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(p.Dir, ".git", "hooks", "post-checkout"), "#!/bin/sh\ntouch "+mark("hook")+"\n")
	_ = os.Chmod(filepath.Join(p.Dir, ".git", "hooks", "post-checkout"), 0o755)
	writeFile(t, filepath.Join(p.Dir, ".gitattributes"), "* filter=x\n")
	writeFile(t, filepath.Join(p.Dir, "planted.txt"), "p\n")
	p2 := f.prepare(t, "1.a")
	if p2.Dir != p.Dir {
		t.Fatal("dir moved")
	}
	for _, rel := range []string{".git/config", ".git/hooks/post-checkout", ".gitattributes", "planted.txt"} {
		if rel == ".git/config" {
			b, _ := os.ReadFile(filepath.Join(p.Dir, rel))
			if strings.Contains(string(b), "filter") || strings.Contains(string(b), "fsmonitor") {
				t.Fatalf("planted config survived: %s", b)
			}
			continue
		}
		if _, err := os.Lstat(filepath.Join(p.Dir, rel)); err == nil {
			t.Fatalf("%s survived", rel)
		}
	}
	for _, n := range []string{"fsm", "smudge", "clean", "hook"} {
		noMarker(t, mark(n))
	}
}

func TestRemoveTreeReadOnly(t *testing.T) {
	d := filepath.Join(realTemp(t), "tree")
	if err := os.MkdirAll(filepath.Join(d, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(d, "a", "b", "f"), "x")
	outside := realTemp(t)
	writeFile(t, filepath.Join(outside, "keep"), "x")
	if err := os.Symlink(outside, filepath.Join(d, "a", "link")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"a/b", "a", "."} {
		if err := os.Chmod(filepath.Join(d, p), 0o555); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeTree(d); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(d); err == nil {
		t.Fatal("tree survived")
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Fatalf("followed a symlink: %v", err)
	}
	if err := New(Options{}).Remove(context.Background(), "", d); err != nil {
		t.Fatal(err)
	}
}

func TestHeadNoCommits(t *testing.T) {
	f := newFixture(t)
	p := f.prepare(t, "1.a")
	got, err := f.w.Head(context.Background(), f.project, p.Branch)
	if err != nil || got != f.base {
		t.Fatalf("head %s %v", got, err)
	}
}

func TestHeadCommitsIdempotentRestart(t *testing.T) {
	f := newFixture(t)
	p := f.prepare(t, "1.a")
	commit(t, p.Dir, "one.txt")
	tip := commit(t, p.Dir, "two.txt")
	ctx := context.Background()
	got, err := f.w.Head(ctx, f.project, p.Branch)
	if err != nil || got != tip {
		t.Fatalf("head %s %v want %s", got, err, tip)
	}
	if r := gitIn(t, f.project, "rev-parse", "refs/heads/"+p.Branch); r != tip {
		t.Fatalf("project branch %s", r)
	}
	if r := gitIn(t, f.project, "rev-parse", "refs/gosplan/incoming/r1/1.a"); r != tip {
		t.Fatalf("incoming %s", r)
	}
	if ty := gitIn(t, f.project, "cat-file", "-t", tip); ty != "commit" {
		t.Fatal(ty)
	}
	if again, err := f.w.Head(ctx, f.project, p.Branch); err != nil || again != tip {
		t.Fatalf("second head %s %v", again, err)
	}
	if again, err := New(f.opts).Head(ctx, f.project, p.Branch); err != nil || again != tip {
		t.Fatalf("restart head %s %v", again, err)
	}
	// A branch with no workspace reads the project ref.
	if got, err := f.w.Head(ctx, f.project, "main"); err != nil || got != f.base {
		t.Fatalf("main %s %v", got, err)
	}
}

func TestHeadRewrittenHistory(t *testing.T) {
	f := newFixture(t)
	p := f.prepare(t, "1.a")
	gitIn(t, p.Dir, "checkout", "-q", "--orphan", "tmp")
	writeFile(t, filepath.Join(p.Dir, "o.txt"), "o\n")
	gitIn(t, p.Dir, "add", "o.txt")
	gitIn(t, p.Dir, "commit", "-q", "-m", "orphan")
	tip := gitIn(t, p.Dir, "rev-parse", "HEAD")
	gitIn(t, p.Dir, "branch", "-f", p.Branch, tip)
	gitIn(t, p.Dir, "checkout", "-q", p.Branch)
	got, err := f.w.Head(context.Background(), f.project, p.Branch)
	if err != nil || got != tip {
		t.Fatalf("head %s %v want %s", got, err, tip)
	}
	if r := gitIn(t, f.project, "rev-parse", "refs/heads/"+p.Branch); r != tip {
		t.Fatalf("project ref %s", r)
	}
}

// hostile asserts Head fails, no host marker exists and project refs and
// config are unchanged.
func hostile(t *testing.T, f *fixture, p core.Prepared, marker string) {
	t.Helper()
	before := refs(t, f.project)
	cfg, _ := os.ReadFile(filepath.Join(f.project, ".git", "config"))
	_, err := f.w.Head(context.Background(), f.project, p.Branch)
	if err == nil {
		t.Fatal("Head succeeded on a hostile workspace")
	}
	t.Logf("Head error: %v", err)
	if marker != "" {
		noMarker(t, marker)
	}
	if after := refs(t, f.project); after != before {
		t.Fatalf("project refs changed:\n%s\n--\n%s", before, after)
	}
	if cfg2, _ := os.ReadFile(filepath.Join(f.project, ".git", "config")); string(cfg2) != string(cfg) {
		t.Fatal("project config changed")
	}
}

func TestHeadHostileConfig(t *testing.T) {
	f := newFixture(t)
	p := f.prepare(t, "1.a")
	commit(t, p.Dir, "one.txt")
	marker := filepath.Join(realTemp(t), "marker")
	// The commands name a host path that is not writable inside the sandbox;
	// the malformed core.bare makes git die at config load so Head errors.
	cfg := "[core]\n\tfsmonitor = touch " + marker + "\n\tpager = touch " + marker + "\n\tbare = nonsense\n" +
		"[alias]\n\trev-parse = !touch " + marker + "\n\tbundle = !touch " + marker + "\n"
	f2, _ := os.OpenFile(filepath.Join(p.Dir, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f2.WriteString(cfg)
	f2.Close()
	hostile(t, f, p, marker)
}

func TestHeadBranchDeleted(t *testing.T) {
	f := newFixture(t)
	p := f.prepare(t, "1.a")
	gitIn(t, p.Dir, "checkout", "-q", "--detach")
	gitIn(t, p.Dir, "branch", "-D", p.Branch)
	hostile(t, f, p, "")
}

func TestHeadBundleSymlink(t *testing.T) {
	f := newFixture(t)
	p := f.prepare(t, "1.a")
	tip := commit(t, p.Dir, "one.txt")
	target := filepath.Join(realTemp(t), "target")
	writeFile(t, target, "x")
	f.w.extract = func(ctx context.Context, dir, out, base, branch string) (string, error) {
		return tip, os.Symlink(target, filepath.Join(out, bundleName))
	}
	hostile(t, f, p, "")
}

func TestHeadClaimedTipMismatch(t *testing.T) {
	f := newFixture(t)
	p := f.prepare(t, "1.a")
	tip := commit(t, p.Dir, "one.txt")
	gitIn(t, p.Dir, "reset", "-q", "--hard", "HEAD~1")
	other := commit(t, p.Dir, "other.txt")
	_ = tip
	real := f.w.extract
	// The extract bundles `other` but claims the other commit (which the
	// project has never seen, so the comparison is what catches the lie).
	f.w.extract = func(ctx context.Context, dir, out, base, branch string) (string, error) {
		if _, err := real(ctx, dir, out, base, branch); err != nil {
			return "", err
		}
		return tip, nil
	}
	_ = other
	hostile(t, f, p, "")
}

func TestHeadTruncatedBundle(t *testing.T) {
	f := newFixture(t)
	p := f.prepare(t, "1.a")
	// A fat commit so the pack is large and truncation lands inside it.
	big := make([]byte, 1<<20)
	for i := range big {
		big[i] = byte(i*7 + i>>8)
	}
	if err := os.WriteFile(filepath.Join(p.Dir, "big.bin"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, p.Dir, "add", "big.bin")
	gitIn(t, p.Dir, "commit", "-q", "-m", "big")
	real := f.w.extract
	f.w.extract = func(ctx context.Context, dir, out, base, branch string) (string, error) {
		tip, err := real(ctx, dir, out, base, branch)
		if err != nil {
			return "", err
		}
		b := filepath.Join(out, bundleName)
		fi, err := os.Stat(b)
		if err != nil {
			return "", err
		}
		return tip, os.Truncate(b, fi.Size()-fi.Size()/3)
	}
	// The project has never seen the objects (alternates only point one way).
	hostile(t, f, p, "")
}

func TestProjectUntouched(t *testing.T) {
	f := newFixture(t)
	snap := func() map[string]string {
		m := map[string]string{}
		for _, rel := range []string{"config", "HEAD"} {
			b, _ := os.ReadFile(filepath.Join(f.project, ".git", rel))
			m[rel] = string(b)
		}
		ents, _ := os.ReadDir(filepath.Join(f.project, ".git", "info"))
		for _, e := range ents {
			b, _ := os.ReadFile(filepath.Join(f.project, ".git", "info", e.Name()))
			m["info/"+e.Name()] = string(b)
		}
		return m
	}
	otherRefs := func() string {
		var keep []string
		for _, l := range strings.Split(refs(t, f.project), "\n") {
			if strings.Contains(l, "refs/heads/gosplan/") || strings.Contains(l, "refs/gosplan/incoming/") {
				continue
			}
			keep = append(keep, l)
		}
		return strings.Join(keep, "\n")
	}
	beforeSnap, beforeRefs := snap(), otherRefs()
	p := f.prepare(t, "1.a")
	commit(t, p.Dir, "one.txt")
	if _, err := f.w.Head(context.Background(), f.project, p.Branch); err != nil {
		t.Fatal(err)
	}
	after := snap()
	for k, v := range beforeSnap {
		if after[k] != v {
			t.Fatalf("%s changed", k)
		}
	}
	if len(after) != len(beforeSnap) {
		t.Fatalf("info/ entries changed: %v", after)
	}
	if otherRefs() != beforeRefs {
		t.Fatal("other refs changed")
	}
}

func TestExtractTimeout(t *testing.T) {
	f := newFixture(t)
	f.opts.ExtractTimeout = 3 * time.Second
	f.w = New(f.opts)
	p := f.prepare(t, "1.a")
	commit(t, p.Dir, "one.txt")
	// A FIFO named by include.path in the workspace's config: git opens it
	// for reading while loading config, which blocks forever with no writer,
	// so both rev-parse and bundle create hang inside the sandbox.
	fifo := filepath.Join(p.Dir, "blocker")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	f2, _ := os.OpenFile(filepath.Join(p.Dir, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f2.WriteString("[include]\n\tpath = " + fifo + "\n")
	f2.Close()
	start := time.Now()
	_, err := f.w.Head(context.Background(), f.project, p.Branch)
	if err == nil {
		t.Fatal("Head succeeded")
	}
	t.Logf("Head error: %v", err)
	if d := time.Since(start); d > f.opts.ExtractTimeout+10*time.Second {
		t.Fatalf("Head took %s", d)
	}
	time.Sleep(200 * time.Millisecond)
	if out, _ := exec.Command("pgrep", "-f", fifo).Output(); len(strings.TrimSpace(string(out))) > 0 {
		t.Fatalf("processes left running: %s", out)
	}
}
