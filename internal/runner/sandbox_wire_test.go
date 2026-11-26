package runner

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/reconcile"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
	"github.com/MaxwellIsaacs/gosplan/internal/verifyexec"
	"github.com/MaxwellIsaacs/gosplan/internal/wsclone"
	"github.com/MaxwellIsaacs/gosplan/internal/wt"
)

func wireConfig(t *testing.T, opt Options) (string, reconcile.Config) {
	t.Helper()
	dir := t.TempDir()
	st, err := state.Open(filepath.Join(dir, "gosplan.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	opt.StateDir = dir
	cfg := buildConfig(opt, budgetTestSpec(t, nil), st, "run", dir, nil, nil, nil)
	return dir, cfg
}

func TestWireOffKeepsTodaysParts(t *testing.T) {
	_, cfg := wireConfig(t, Options{Claude: "claude", MaxTurns: 1})
	l, w, reset, v := cfg.Launcher, cfg.Workspace, cfg.ResetWorktree, cfg.Verifier
	if _, ok := l.(attemptLauncher); !ok {
		t.Fatalf("launcher %T, want attemptLauncher", l)
	}
	if _, ok := w.(wt.Git); !ok {
		t.Fatalf("workspace %T, want wt.Git", w)
	}
	if reset == nil {
		t.Fatal("ResetWorktree is nil with the sandbox off")
	}
	if ve := v.(verifyexec.Exec); ve.SandboxProfile != "" {
		t.Fatalf("verifier has a sandbox profile %q with the sandbox off", ve.SandboxProfile)
	}
}

func TestWireOnUsesSandboxParts(t *testing.T) {
	opt, sb := sbflagSetup(t, false)
	opt.Sandbox = SandboxOn
	opt.sb = sb
	opt.Claude, opt.MaxTurns = "claude", 1
	dir, cfg := wireConfig(t, opt)
	l, w, reset, v := cfg.Launcher, cfg.Workspace, cfg.ResetWorktree, cfg.Verifier
	if _, ok := l.(sandboxLauncher); !ok {
		t.Fatalf("launcher %T, want sandboxLauncher", l)
	}
	if _, ok := w.(*wsclone.Workspace); !ok {
		t.Fatalf("workspace %T, want *wsclone.Workspace", w)
	}
	if reset != nil {
		t.Fatal("ResetWorktree is set with the sandbox on")
	}
	want := filepath.Join(dir, verifyProfileFile)
	if ve := v.(verifyexec.Exec); ve.SandboxProfile != want {
		t.Fatalf("SandboxProfile %q, want %q", ve.SandboxProfile, want)
	}
}

func TestWireRunDirFiles(t *testing.T) {
	opt, sb := sbflagSetup(t, false)
	opt.Sandbox = SandboxOn
	opt.sb = sb
	opt.Stderr = os.Stderr
	rd := t.TempDir()
	if _, err := prepareSandboxRun(&opt, "run", rd); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{verifyProfileFile} {
		fi, err := os.Stat(filepath.Join(rd, f))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v, %v", f, fi, err)
		}
	}
	if fi, err := os.Stat(filepath.Join(rd, probeCwdDir)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("probe-cwd: %v, %v", fi, err)
	}
	if d := probeDir(opt, rd); d != filepath.Join(rd, probeCwdDir) {
		t.Fatalf("probeDir = %q", d)
	}
	off := opt
	off.Sandbox = SandboxOff
	if d := probeDir(off, rd); d != "" {
		t.Fatalf("probeDir with the sandbox off = %q", d)
	}
}
