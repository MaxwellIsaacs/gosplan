// Package wsclone gives each worker a repository of its own (spec §5): the
// core.Workspace and reconcile.BaseComputer of OPERATION_IRONCLAD.
//
// THE RULE: the orchestrator never runs git, or anything else, with its own
// privileges in a directory a worker has written. The only git commands that
// run in a workspace on the host are the ones in Prepare, on a directory
// Prepare itself has just created. Everything after the worker has run
// happens inside a sandbox (the extract in Head) or in the project
// repository on plain data (the ingest in Head).
//
// Prepare removes the previous attempt's directory without git, creates a
// fresh repository whose object store is the project's through
// objects/info/alternates, and points the project's task branch at the base.
// The base is recorded outside the workspace, in
// <ExtractRoot>/<task>/base, so Head never reads it from a directory the
// worker wrote and still works after a restart of `gosplan run`.
//
// Head, for a task branch whose workspace exists, runs git inside the
// extract sandbox (workspace read-only, no network) to learn the claimed tip
// and to bundle base..branch into a fresh out dir, validates the hostile
// output, fetches the bundle into the project with fsck on, and reads the
// head back from the ingested ref, never from the worker's output.
//
// Options fields beyond the spec: Root is the workspace root of
// core.PrepareRequest.Root (Head has no request, so it needs it to find the
// workspace after a restart); 3.a sets it. Every other field is as 1.a laid
// it down. The zero value of Root disables the extract path (Head then reads
// the project ref as wt.Git does).
package wsclone

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
	"github.com/MaxwellIsaacs/gosplan/internal/wt"
)

// Options configures a Workspace.
type Options struct {
	Sandbox        func(workdir string, out string) (sandbox.Profile, error) // extract profile, built by runner
	ExtractTimeout time.Duration                                             // bound of the extract and of the ingest fetch; 0 = none
	ExtractRoot    string                                                    // <run dir>/extract
	Env            []string                                                  // the extract environment of 5.3
	Root           string                                                    // workspace root (core.PrepareRequest.Root); needed by Head
}

// Workspace implements core.Workspace and reconcile.BaseComputer.
type Workspace struct {
	o Options

	// extract is the hostile step; tests replace it.
	extract func(ctx context.Context, dir, outDir, base, branch string) (tip string, err error)
}

var (
	_ core.Workspace = (*Workspace)(nil)
	_ interface {
		ComputeBase(ctx context.Context, project, base string, heads []string) (string, error)
	} = (*Workspace)(nil)
)

var (
	fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)
	git     = wt.Git{}
)

const (
	baseFile   = "base"
	bundleName = "result.bundle"
	// maxTipOutput bounds what is read from the hostile stdout: a SHA-1 hex
	// tip plus a newline, with slack so over-long output is detected
	// (and rejected by the pattern) rather than truncated into validity.
	maxTipOutput = 2 * (40 + 1)
)

// New returns a Workspace.
func New(o Options) *Workspace {
	w := &Workspace{o: o}
	w.extract = w.sandboxedExtract
	return w
}

// ---- git helpers (host, through gitx) -------------------------------------

// runGit runs git through gitx in dir with ctx cancelling by kill.
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := gitx.Repo{Dir: dir}.Command(args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			killGroup(cmd)
		case <-done:
		}
	}()
	err := cmd.Wait()
	close(done)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), cerr)
		}
		return strings.TrimSpace(out.String()), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

func killGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
}

// ---- Prepare ---------------------------------------------------------------

// Prepare creates the task's workspace: a repository of its own at the base.
func (w *Workspace) Prepare(ctx context.Context, req core.PrepareRequest) (core.Prepared, error) {
	branch := wt.BranchName(req.Run, req.Task)
	dir := filepath.Join(req.Root, req.Run, req.Task)
	p := core.Prepared{Dir: dir, Branch: branch}
	if _, err := runGit(ctx, req.Project, "check-ref-format", "refs/heads/"+branch); err != nil {
		return p, fmt.Errorf("wsclone: invalid branch name %q", branch)
	}
	if err := checkComponent(req.Run); err != nil {
		return p, err
	}
	if err := checkComponent(req.Task); err != nil {
		return p, err
	}
	base, err := git.ComputeBase(ctx, req.Project, req.BaseSHA, req.DepHeads)
	if err != nil {
		return p, err
	}
	p.BaseSHA = base

	objects, err := runGit(ctx, req.Project, "rev-parse", "--git-path", "objects")
	if err != nil {
		return p, err
	}
	if !filepath.IsAbs(objects) {
		objects = filepath.Join(req.Project, objects)
	}
	objects, err = filepath.Abs(objects)
	if err != nil {
		return p, err
	}

	// The previous attempt: never a git command in it.
	if err := removeTree(dir); err != nil {
		return p, err
	}
	if w.o.ExtractRoot != "" {
		if err := removeTree(filepath.Join(w.o.ExtractRoot, req.Task)); err != nil {
			return p, err
		}
	}
	// A stale ingested ref of a previous attempt must not outlive it.
	if _, err := runGit(ctx, req.Project, "update-ref", "-d", incomingRef(req.Run, req.Task)); err != nil {
		return p, err
	}

	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return p, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return p, err
	}
	// The one moment git runs in a workspace: it is new and ours.
	if _, err := runGit(ctx, dir, "init", "-q", "--template=", "--initial-branch="+branch); err != nil {
		return p, err
	}
	info := filepath.Join(dir, ".git", "objects", "info")
	if err := os.MkdirAll(info, 0o700); err != nil {
		return p, err
	}
	if err := os.WriteFile(filepath.Join(info, "alternates"), []byte(objects+"\n"), 0o600); err != nil {
		return p, err
	}
	if _, err := runGit(ctx, dir, "reset", "-q", "--hard", base); err != nil {
		return p, err
	}
	if _, err := runGit(ctx, req.Project, "update-ref", "refs/heads/"+branch, base); err != nil {
		return p, err
	}
	if w.o.ExtractRoot != "" {
		td := filepath.Join(w.o.ExtractRoot, req.Task)
		if err := os.MkdirAll(td, 0o700); err != nil {
			return p, err
		}
		if err := os.WriteFile(filepath.Join(td, baseFile), []byte(base+"\n"), 0o600); err != nil {
			return p, err
		}
	}
	return p, nil
}

func checkComponent(s string) error {
	if s == "" || s == "." || s == ".." || strings.ContainsRune(s, '/') {
		return fmt.Errorf("wsclone: unsafe path component %q", s)
	}
	return nil
}

func incomingRef(run, task string) string { return "refs/gosplan/incoming/" + run + "/" + task }

// removeTree deletes dir without git and without following symlinks: every
// directory gets u+w first (a worker, or Go's module cache, leaves 0555).
func removeTree(dir string) error {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			// An unreadable directory: make it accessible and retry its listing.
			if d != nil && d.IsDir() {
				if cerr := chmodUW(path); cerr != nil {
					return cerr
				}
				return nil
			}
			return err
		}
		if d.IsDir() {
			return chmodUW(path)
		}
		return nil
	})
	if err != nil {
		// A directory 0000 may need a second pass after it was chmodded.
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if d != nil && d.IsDir() {
				_ = chmodUW(path)
			}
			return nil
		})
	}
	return os.RemoveAll(dir)
}

func chmodUW(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.IsDir() { // swapped for a symlink or file under us: leave it
		return nil
	}
	return os.Chmod(path, fi.Mode().Perm()|0o700)
}

// ---- Head ------------------------------------------------------------------

// Head returns the full SHA of the branch tip. For a task branch whose
// workspace exists it extracts in the sandbox and ingests the bundle.
func (w *Workspace) Head(ctx context.Context, project, branch string) (string, error) {
	run, task, ok := w.taskOf(branch)
	if !ok {
		return git.Head(ctx, project, branch)
	}
	base, ok := w.recordedBase(task)
	if !ok {
		return git.Head(ctx, project, branch)
	}
	dir := filepath.Join(w.o.Root, run, task)

	outDir, err := w.newOutDir(task)
	if err != nil {
		return "", err
	}
	claimed, err := w.extract(ctx, dir, outDir, base, branch)
	if err != nil {
		return "", err
	}
	if !fullSHA.MatchString(claimed) {
		return "", errors.New("wsclone: extract: the workspace's branch tip is not a 40-character SHA")
	}
	if claimed == base {
		return base, nil
	}
	if err := checkBundle(outDir); err != nil {
		return "", err
	}
	ictx := ctx
	if w.o.ExtractTimeout > 0 {
		var cancel context.CancelFunc
		ictx, cancel = context.WithTimeout(ctx, w.o.ExtractTimeout)
		defer cancel()
	}
	ref := incomingRef(run, task)
	if _, err := runGit(ictx, project,
		"-c", "fetch.fsckObjects=true", "-c", "transfer.fsckObjects=true",
		"fetch", "--no-tags", "--no-write-fetch-head", filepath.Join(outDir, bundleName),
		"+refs/heads/"+branch+":"+ref); err != nil {
		return "", fmt.Errorf("wsclone: ingest: %w", err)
	}
	got, err := runGit(ctx, project, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	if !fullSHA.MatchString(got) {
		return "", fmt.Errorf("wsclone: ingested ref %s is not a SHA", ref)
	}
	if got != claimed {
		_, _ = runGit(ctx, project, "update-ref", "-d", ref)
		return "", fmt.Errorf("wsclone: the workspace claimed tip %s but its bundle carries %s", claimed, got)
	}
	if _, err := runGit(ctx, project, "update-ref", "refs/heads/"+branch, got); err != nil {
		return "", err
	}
	return got, nil
}

// taskOf derives (run, task) from a task branch name and reports whether
// its workspace exists on disk.
func (w *Workspace) taskOf(branch string) (run, task string, ok bool) {
	if w.o.Root == "" {
		return "", "", false
	}
	rest, found := strings.CutPrefix(branch, "gosplan/")
	if !found {
		return "", "", false
	}
	run, task, found = strings.Cut(rest, "/")
	if !found || checkComponent(run) != nil || checkComponent(task) != nil {
		return "", "", false
	}
	fi, err := os.Lstat(filepath.Join(w.o.Root, run, task))
	if err != nil || !fi.IsDir() {
		return "", "", false
	}
	return run, task, true
}

func (w *Workspace) recordedBase(task string) (string, bool) {
	if w.o.ExtractRoot == "" {
		return "", false
	}
	b, err := os.ReadFile(filepath.Join(w.o.ExtractRoot, task, baseFile))
	if err != nil {
		return "", false
	}
	s := strings.TrimSpace(string(b))
	if !fullSHA.MatchString(s) {
		return "", false
	}
	return s, true
}

// newOutDir creates <ExtractRoot>/<task>/<n>, n the next free number.
func (w *Workspace) newOutDir(task string) (string, error) {
	td := filepath.Join(w.o.ExtractRoot, task)
	ents, err := os.ReadDir(td)
	if err != nil {
		return "", err
	}
	next := 1
	for _, e := range ents {
		if n, err := strconv.Atoi(e.Name()); err == nil && n >= next {
			next = n + 1
		}
	}
	out := filepath.Join(td, strconv.Itoa(next))
	if err := os.Mkdir(out, 0o700); err != nil {
		return "", err
	}
	return out, nil
}

// checkBundle validates the only hostile file Head reads: a regular file,
// by Lstat, directly in outDir.
func checkBundle(outDir string) error {
	fi, err := os.Lstat(filepath.Join(outDir, bundleName))
	if err != nil {
		return fmt.Errorf("wsclone: extract produced no bundle: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("wsclone: extract's %s is not a regular file (%s)", bundleName, fi.Mode().Type())
	}
	return nil
}

// capWriter keeps at most max bytes and counts the rest as overflow.
type capWriter struct {
	buf      bytes.Buffer
	max      int
	overflow bool
}

func (c *capWriter) Write(p []byte) (int, error) {
	room := c.max - c.buf.Len()
	if room < len(p) {
		c.overflow = true
		if room > 0 {
			c.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return c.buf.Write(p)
}

// sandboxedExtract is the one place a process runs on the host's behalf on
// the worker's directory, and it runs inside the extract profile.
func (w *Workspace) sandboxedExtract(ctx context.Context, dir, outDir, base, branch string) (string, error) {
	if w.o.Sandbox == nil {
		return "", errors.New("wsclone: no extract sandbox profile configured")
	}
	prof, err := w.o.Sandbox(dir, outDir)
	if err != nil {
		return "", err
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return "", err
	}
	if gitBin, err = filepath.Abs(gitBin); err != nil {
		return "", err
	}
	ref := "refs/heads/" + branch
	var tipOut capWriter
	tipOut.max = maxTipOutput
	if err := w.runSandboxed(ctx, prof, &tipOut,
		[]string{gitBin, "rev-parse", "--verify", "--end-of-options", ref + "^{commit}"}); err != nil {
		return "", fmt.Errorf("wsclone: extract rev-parse: %w", err)
	}
	if tipOut.overflow {
		return "", errors.New("wsclone: extract rev-parse printed too much")
	}
	tip := strings.TrimSuffix(tipOut.buf.String(), "\n")
	if !fullSHA.MatchString(tip) {
		return "", errors.New("wsclone: the workspace's branch tip is not a 40-character SHA")
	}
	if tip == base {
		return tip, nil
	}
	if err := w.runSandboxed(ctx, prof, io.Discard,
		[]string{gitBin, "bundle", "create", filepath.Join(outDir, bundleName), base + ".." + ref}); err != nil {
		return "", fmt.Errorf("wsclone: extract bundle: %w", err)
	}
	return tip, nil
}

// runSandboxed runs inner inside prof with the extract environment and the
// extract timeout, killing the process group on timeout.
func (w *Workspace) runSandboxed(ctx context.Context, prof sandbox.Profile, stdout io.Writer, inner []string) error {
	argv, err := sandbox.Argv(prof, inner)
	if err != nil {
		return err
	}
	if w.o.ExtractTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, w.o.ExtractTimeout)
		defer cancel()
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append([]string(nil), w.o.Env...)
	if prof.Scope != nil {
		// systemd-run --user needs the user bus; Argv unsets both inside (spec 3.4).
		for _, n := range []string{"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"} {
			if v := os.Getenv(n); v != "" {
				cmd.Env = append(cmd.Env, n+"="+v)
			}
		}
	}
	cmd.Dir = w.o.ExtractRoot
	cmd.Stdout = stdout
	cmd.Stderr = io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			killGroup(cmd)
		case <-done:
		}
	}()
	werr := cmd.Wait()
	close(done)
	if cerr := ctx.Err(); cerr != nil {
		killGroup(cmd)
		return cerr
	}
	return werr
}

// ---- Remove, Integrate, ComputeBase ---------------------------------------

// Remove deletes a workspace directory (no git).
func (w *Workspace) Remove(ctx context.Context, project, dir string) error {
	return removeTree(dir)
}

// Integrate creates or resets branch at baseSHA and merges heads in order.
func (w *Workspace) Integrate(ctx context.Context, project, branch, baseSHA string, heads []string) (string, error) {
	return git.Integrate(ctx, project, branch, baseSHA, heads)
}

// ComputeBase recomputes a task base from the run base and the dependency heads.
func (w *Workspace) ComputeBase(ctx context.Context, project, base string, heads []string) (string, error) {
	return git.ComputeBase(ctx, project, base, heads)
}
