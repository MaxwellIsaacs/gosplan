package verify

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
)

// cmdOutcome is the result of one verification command.
type cmdOutcome struct {
	ExitCode    int
	Duration    time.Duration
	TimedOut    bool
	Interrupted bool  // the verifier's own context was cancelled
	Err         error // non-nil only if the command could not be started

	// SandboxErr is set when a sandbox is in use and it did not start the
	// command (no start byte arrived, or the argv could not be built). The
	// command did not run; ExitCode is -1.
	SandboxErr error
}

// sandboxStartScript writes the start byte to the inherited pipe, closes it
// and execs bash on the shell text passed as $1, never interpolated. The
// pipe's write end is the script's stdin (fd 0), not a higher fd: pasta
// closes every inherited fd above 2, and the command's own stdin is
// /dev/null once the byte is written.
const sandboxStartScript = `printf x >&0 && exec 0</dev/null && exec bash -c "$1"`

// sandboxShell is the interpreter of the start script; bwrap's view binds
// /bin (see sandbox.SystemRoots).
const sandboxShell = "/bin/sh"

// runCommand runs shell via bash -c in dir with the given environment.
//
// Output always goes to outPath (a file, never a pipe), so a child that
// keeps running cannot block Wait. The command gets its own process group.
// The group is SIGKILLed on timeout, on cancellation, and after the shell
// exits, so background children do not outlive the verdict.
//
// Limitation: a child that calls setsid() leaves the group. Stopping those
// needs a sandbox (D7), not this function.
func runCommand(ctx context.Context, dir string, env []string, shell string, timeout time.Duration, outPath string, roBinds []string) cmdOutcome {
	return runCommandIn(ctx, sandboxTemplate.Load(), dir, env, shell, timeout, outPath, roBinds)
}

// runCommandIn is runCommand with an explicit sandbox template: tmpl nil
// runs shell unsandboxed, otherwise inside a copy of *tmpl (sandboxedCommand).
// runCommand passes the process-wide template; RunGates passes its own.
func runCommandIn(ctx context.Context, tmpl *sandbox.Profile, dir string, env []string, shell string, timeout time.Duration, outPath string, roBinds []string) cmdOutcome {
	out, err := os.Create(outPath)
	if err != nil {
		return cmdOutcome{ExitCode: -1, Err: err}
	}
	defer out.Close()

	var cmd *exec.Cmd
	startR := -1 // read end of the start-byte pipe; -1 = unsandboxed
	if tmpl != nil {
		var w *os.File
		var serr error
		cmd, startR, w, serr = sandboxedCommand(*tmpl, dir, env, shell, outPath, roBinds)
		if serr != nil {
			return cmdOutcome{ExitCode: -1, SandboxErr: serr}
		}
		defer syscall.Close(startR)
		defer w.Close()
	} else {
		cmd = exec.Command("bash", "-c", shell)
		cmd.Dir = dir
		cmd.Env = env
	}
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 5 * time.Second

	start := time.Now()
	if err := cmd.Start(); err != nil {
		if startR >= 0 {
			return cmdOutcome{ExitCode: -1, SandboxErr: fmt.Errorf("start sandbox: %w", err)}
		}
		return cmdOutcome{ExitCode: -1, Err: err}
	}
	if startR >= 0 {
		// The child has its own copy of the write end; drop ours so EOF
		// means every holder is gone.
		_ = cmd.Stdin.(*os.File).Close()
	}
	pgid := cmd.Process.Pid

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	res := cmdOutcome{}
	select {
	case err := <-done:
		res = finish(cmd, err, start)
	case <-timer.C:
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		err := <-done
		res = finish(cmd, err, start)
		res.TimedOut = true
		res.ExitCode = -1
	case <-ctx.Done():
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		err := <-done
		res = finish(cmd, err, start)
		res.Interrupted = true
		res.ExitCode = -1
	}
	// Reap anything the shell left behind in its group.
	//
	// Known limit (not fixed in M1): the shell has been reaped by now, so if
	// every member of the group has also exited, the pgid number is free and
	// the kernel could in theory hand it to an unrelated new process group
	// before this call, which would then be killed. The window is tiny
	// (microseconds, and PIDs are allocated sequentially). A pidfd or a cgroup
	// per command (D7, systemd-run scope) would close it.
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	res.Duration = time.Since(start)
	if startR >= 0 && !res.TimedOut && !res.Interrupted && !gotStartByte(startR) {
		res.ExitCode = -1
		res.Err = nil
		res.SandboxErr = fmt.Errorf("sandbox did not start the command: %s", firstLine(outPath))
	}
	return res
}

// sandboxedCommand builds the command that runs shell inside tmpl with dir
// as its read-write workdir. It returns the command, the read end of the
// start-byte pipe and the write end (already the command's stdin).
func sandboxedCommand(tmpl sandbox.Profile, dir string, env []string, shell, outPath string, roBinds []string) (*exec.Cmd, int, *os.File, error) {
	p := tmpl
	p.Workdir = dir
	p.WorkdirRO = false
	p.Home = envValue(env, "HOME")
	p.HomeDst = p.Home
	p.ROBinds = roBinds
	if tmpl.Scope != nil {
		sc := *tmpl.Scope
		sc.Unit += "-" + sanitize(filepath.Base(outPath))
		p.Scope = &sc
	}
	view := append(append([]sandbox.Mount{}, p.System...), p.Mounts...)
	cenv := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			kv = "PATH=" + sandbox.ViewPath(strings.TrimPrefix(kv, "PATH="), view)
		}
		cenv = append(cenv, kv)
	}
	if p.Scope != nil {
		// systemd-run --user needs the user bus; Argv unsets both inside (spec 3.4).
		for _, n := range []string{"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"} {
			if v := os.Getenv(n); v != "" {
				cenv = append(cenv, n+"="+v)
			}
		}
	}
	// --sandbox-verify-env: the profile names the variables (names only, so
	// the verify cache partition and the base-gate key hash names, never
	// values); the value is this process's, carried in the command's
	// environment, never in a file or an argv. Argv leaves a passed name out
	// of the scope's --unsetenv list.
	cenv = sandbox.ApplyPassEnv(cenv, p.PassEnv, os.Getenv)
	inner := []string{sandboxShell, "-c", sandboxStartScript, "sh", shell}
	argv, err := sandbox.Argv(p, inner)
	if err != nil {
		return nil, -1, nil, err
	}
	var fds [2]int
	if err := syscall.Pipe2(fds[:], syscall.O_CLOEXEC); err != nil {
		return nil, -1, nil, err
	}
	// The read end is polled without blocking after the command is gone.
	if err := syscall.SetNonblock(fds[0], true); err != nil {
		syscall.Close(fds[0])
		syscall.Close(fds[1])
		return nil, -1, nil, err
	}
	w := os.NewFile(uintptr(fds[1]), "sandbox-start-pipe")
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = cenv
	cmd.Stdin = w
	return cmd, fds[0], w, nil
}

func envValue(env []string, key string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], key+"="); ok {
			return v
		}
	}
	return ""
}

// gotStartByte reports whether the inner command wrote its start byte. The
// byte stays buffered in the pipe after its writers are gone, and the read
// end is non-blocking, so "empty" never waits.
func gotStartByte(fd int) bool {
	var b [1]byte
	n, err := syscall.Read(fd, b[:])
	return err == nil && n == 1
}

// firstLine returns the first non-empty line of the file (bwrap's first
// stderr line when it failed before the command).
func firstLine(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return "no output"
}

func finish(cmd *exec.Cmd, err error, _ time.Time) cmdOutcome {
	out := cmdOutcome{ExitCode: -1}
	if cmd.ProcessState != nil {
		out.ExitCode = cmd.ProcessState.ExitCode()
	}
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) && out.ExitCode == -1 {
			out.Err = err
		}
	}
	return out
}

// commandEnv is the environment verification commands run with. It is built
// from scratch: nothing from the verifier's own environment leaks in except
// PATH (needed to find toolchains) and LANG. HOME is a fresh directory, so
// per-user config, caches and git config are not shared with the verifier.
func commandEnv(home string) []string {
	env := []string{
		"PATH=" + absolutePath(os.Getenv("PATH")),
		"HOME=" + home,
		"LANG=" + getenvDefault("LANG", "C.UTF-8"),
		"TERM=dumb",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_TERMINAL_PROMPT=0",
	}
	return env
}

// absolutePath keeps only absolute PATH entries. A relative or empty entry
// resolves against the command's working directory, which is the export.
func absolutePath(p string) string {
	var keep []string
	for _, d := range filepath.SplitList(p) {
		if filepath.IsAbs(d) {
			keep = append(keep, d)
		}
	}
	return strings.Join(keep, string(filepath.ListSeparator))
}

func getenvDefault(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// logPathFor returns the per-command output path. Output is always written
// to a file, so it lands in logDir if given, or in workDir otherwise.
func logPathFor(dir, task, name string) string {
	return filepath.Join(dir, fmt.Sprintf("%s.%s.log", sanitize(task), sanitize(name)))
}

func sanitize(s string) string {
	b := make([]rune, 0, len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b = append(b, r)
		default:
			b = append(b, '_')
		}
	}
	return string(b)
}
