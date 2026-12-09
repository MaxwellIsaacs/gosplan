package runner

// Wiring of the sandbox into a run (OPERATION_IRONCLAD task 3.a): the files
// of the run directory (spec §7, §9, §12), the prober's working directory
// (§6.4) and the sandboxed parts of buildConfig (§3.1, §5, §12).

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/MaxwellIsaacs/gosplan/internal/core"
	"github.com/MaxwellIsaacs/gosplan/internal/driver"
	"github.com/MaxwellIsaacs/gosplan/internal/mutation"
	"github.com/MaxwellIsaacs/gosplan/internal/reconcile"
	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
	"github.com/MaxwellIsaacs/gosplan/internal/verifyexec"
	"github.com/MaxwellIsaacs/gosplan/internal/wsclone"
)

// Names inside the run directory.
const (
	sandboxRulesFile   = "sandbox.nft"
	verifyProfileFile  = "verify-profile.json"
	probeCwdDir        = "probe-cwd"
	hostNetNotice      = "sandbox network host: the worker reaches every localhost service and abstract socket of this machine"
	verifyScopeTaskTag = "run" // the verify template is per run; the verifier appends the command's own suffix
)

// gitEnv are the GIT_* settings of verify's commandEnv (spec §5.3, §12).
var gitEnv = []string{
	"GIT_CONFIG_NOSYSTEM=1",
	"GIT_CONFIG_GLOBAL=/dev/null",
	"GIT_NO_REPLACE_OBJECTS=1",
	"GIT_TERMINAL_PROMPT=0",
}

func (o Options) sandboxOn() bool { return o.sandboxMode() == SandboxOn && o.sb != nil }

// probeDir is the empty working directory of the operator's own claude
// calls (spec §6.4): <run dir>/probe-cwd with the sandbox on, else "".
func probeDir(opt Options, runDir string) string {
	if !opt.sandboxOn() {
		return ""
	}
	d := filepath.Join(runDir, probeCwdDir)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return ""
	}
	return d
}

// writePrivate writes b to path with mode 0600.
func writePrivate(path string, b []byte) error {
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// prepareSandboxRun writes the sandbox's files into the run directory and
// returns the report notes. With the sandbox off it does nothing.
func prepareSandboxRun(opt *Options, run, runDir string) ([]string, error) {
	if !opt.sandboxOn() {
		return nil, nil
	}
	sb, s := opt.sb, opt.SandboxOpts
	if err := os.MkdirAll(filepath.Join(runDir, probeCwdDir), 0o700); err != nil {
		return nil, err
	}
	if sb.net == sandbox.NetPasta || sb.verifyNet == sandbox.NetPasta {
		rules, err := sandboxRuleset(s)
		if err != nil {
			return nil, err
		}
		sb.rules = filepath.Join(runDir, sandboxRulesFile)
		if err := writePrivate(sb.rules, []byte(rules)); err != nil {
			return nil, err
		}
	}
	b, err := json.Marshal(verifyProfileTemplate(*opt, sb, run, verifyScopeTaskTag, 0))
	if err != nil {
		return nil, err
	}
	if err := writePrivate(filepath.Join(runDir, verifyProfileFile), b); err != nil {
		return nil, err
	}
	var notes []string
	if s.Net == sandbox.NetHost || s.VerifyNet == sandbox.NetHost {
		fmt.Fprintln(opt.Stderr, "gosplan run: "+hostNetNotice)
		notes = append(notes, hostNetNotice)
	}
	return notes, nil
}

// sandboxRuleset is the nft ruleset of the pasta network: the host's
// resolvers and the deny list.
func sandboxRuleset(s SandboxOptions) (string, error) {
	deny, err := sandbox.DenyList(s.NetDeny)
	if err != nil {
		return "", fmt.Errorf("sandbox net deny: %w", err)
	}
	resolvers, err := sandbox.HostResolvers("/etc/resolv.conf")
	if err != nil {
		return "", fmt.Errorf("sandbox resolvers: %w", err)
	}
	rules, err := sandbox.Ruleset(resolvers, deny)
	if err != nil {
		return "", fmt.Errorf("sandbox ruleset: %w", err)
	}
	return rules, nil
}

// extractEnv is the fixed environment of the extract step (spec §5.3).
func extractEnv(sb *sandboxSetup, view []sandbox.Mount) []string {
	return append([]string{
		"HOME=" + sandbox.DefaultHomeDst,
		"PATH=" + sandbox.ViewPath(os.Getenv("PATH"), view),
	}, gitEnv...)
}

// sandboxView is every path the inside sees outside the workdir and home.
func sandboxView(opt Options, sb *sandboxSetup) []sandbox.Mount {
	return append(append([]sandbox.Mount(nil), sb.system...), extraMounts(opt.SandboxOpts)...)
}

// mutationEnv is the environment of a sandboxed mutation run (spec §12).
func mutationEnv(view []sandbox.Mount) []string {
	lang := os.Getenv("LANG")
	if lang == "" {
		lang = "C.UTF-8"
	}
	return append([]string{
		"PATH=" + sandbox.ViewPath(os.Getenv("PATH"), view),
		"HOME=" + sandbox.DefaultHomeDst,
		"LANG=" + lang,
		"TERM=dumb",
		"GOCACHE=" + sandbox.DefaultHomeDst + "/.cache/go-build",
		"GOPATH=" + sandbox.DefaultHomeDst + "/go",
	}, gitEnv...)
}

// mutationWrap is mutation.Options.Wrap for one verified attempt.
func mutationWrap(opt Options, run, runDir string, ref core.AttemptRef, home *string) func(argv []string, dir, cfgPath, outDir string) ([]string, []string, error) {
	sb := opt.sb
	return func(argv []string, dir, cfgPath, outDir string) ([]string, []string, error) {
		view := sandboxView(opt, sb)
		if len(argv) == 0 || !sandbox.Inside(argv[0], view) {
			bin := ""
			if len(argv) > 0 {
				bin = argv[0]
			}
			return nil, nil, fmt.Errorf("gremlins %s is not inside the sandbox view", bin)
		}
		p, err := mutationProfile(opt, sb, run, runDir, ref.Task, ref.Attempt, dir, cfgPath, outDir)
		if err != nil {
			return nil, nil, err
		}
		*home = p.Home
		wrapped, err := sandbox.Argv(p, argv)
		if err != nil {
			return nil, nil, err
		}
		env := mutationEnv(view)
		if p.Scope != nil {
			for _, n := range []string{"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"} {
				if v := os.Getenv(n); v != "" {
					env = append(env, n+"="+v)
				}
			}
		}
		// --sandbox-verify-env, by sandboxedCommand's rule: replace, never
		// a second entry of one name.
		env = sandbox.ApplyPassEnv(env, p.PassEnv, os.Getenv)
		return wrapped, env, nil
	}
}

// runMutation is the advisory mutation call of OnVerdict, sandboxed when the
// sandbox is on.
func runMutation(ctx context.Context, opt Options, run, runDir string, ref core.AttemptRef, req core.VerifyRequest) mutation.Report {
	mo := mutation.Options{
		Project: req.Project, BaseSHA: req.Base, HeadSHA: req.Head, Gremlins: opt.Gremlins,
		OutPath: filepath.Join(runDir, "mutation", fmt.Sprintf("%s.%d.json", ref.Task, ref.Attempt)),
	}
	if !opt.sandboxOn() {
		return mutation.Run(ctx, mo)
	}
	var home string
	mo.Wrap = mutationWrap(opt, run, runDir, ref, &home)
	rep := mutation.Run(ctx, mo)
	if home != "" {
		_ = removeTree(home)
	}
	return rep
}

// sandboxConfig is the one hook of the sandbox in buildConfig: with the
// sandbox on it swaps in the sandboxed launcher, workspace and verifier
// (spec §3.1, §5, §12); off, cfg is returned unchanged.
func sandboxConfig(opt Options, cfg reconcile.Config, run, runDir string, store *state.Store) reconcile.Config {
	if !opt.sandboxOn() {
		return cfg
	}
	sb, s := opt.sb, opt.SandboxOpts
	view := sandboxView(opt, sb)

	rec := &sourceRecorder{runDir: runDir, rec: newSandboxRecord(opt)}
	onSource := func(src string) { _ = rec.record(src) }
	l := newSandboxLauncher(opt, sb, run, runDir, attemptLauncher{next: driver.Exec{}}, onSource)
	if s.Credential != CredentialNone {
		co := credOptions(opt)
		co.Refresh = credRefresh(opt, runDir, store)
		l.cred = func(ctx context.Context) (sandbox.Credential, error) { return sandbox.ResolveCredential(ctx, co) }
	}
	cfg.Launcher = l

	extractRoot := filepath.Join(runDir, "extract")
	_ = os.MkdirAll(extractRoot, 0o700)
	cfg.Workspace = wsclone.New(wsclone.Options{
		Sandbox: func(workdir, out string) (sandbox.Profile, error) {
			// workdir is <root>/<run>/<task>, out is <extract>/<task>/<n>.
			attempt, _ := strconv.Atoi(filepath.Base(out))
			return extractProfile(opt, sb, run, runDir, filepath.Base(workdir), attempt, workdir, out)
		},
		ExtractTimeout: s.ExtractTimeout,
		ExtractRoot:    extractRoot,
		Env:            extractEnv(sb, view),
		Root:           cfg.WorktreeRoot,
	})
	cfg.ResetWorktree = nil
	profile := filepath.Join(runDir, verifyProfileFile)
	cfg.Verifier = verifyexec.Exec{
		GosplanBin: opt.GosplanBin, Timeout: opt.VerifyTimeout, OutDir: filepath.Join(runDir, "verify"),
		SandboxProfile: profile,
	}
	// The cached verifier and the merge and tip gates use the same verify
	// profile; cfg.Verifier stays uncached (resume re-verifies with it).
	cacheDir := applyVerifyCache(opt, &cfg, profile)
	applyGates(opt, &cfg, store, run, profile, cacheDir)
	return cfg
}
