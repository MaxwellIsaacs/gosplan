// Command nr is the nightrunner M1 tool: the verifier and the event-log
// replay check. Exit codes for `verify`: 0 pass, 1 gates failed, 2 could
// not verify (infrastructure). See ~/specs/nightrunner-go/m1/01-verify-contract.md.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"forgejo.local/max/nightrunner/internal/events"
	"forgejo.local/max/nightrunner/internal/gitx"
	"forgejo.local/max/nightrunner/internal/verify"
)

const version = "0.1.0-m1"

const (
	exitPass  = 0
	exitFail  = 1
	exitError = 2
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(exitError)
	}
	switch os.Args[1] {
	case "verify":
		os.Exit(cmdVerify(os.Args[2:]))
	case "replay":
		os.Exit(cmdReplay(os.Args[2:]))
	case "version":
		fmt.Println(version)
		os.Exit(exitPass)
	default:
		usage()
		os.Exit(exitError)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  nr verify --project DIR --task ID --base REF --head REF [--scope GLOB ...] [--allow-new-protected] [--cache DIR] [--logs DIR] [--json]
  nr replay --log FILE --state FILE --check
  nr version`)
}

// multiFlag collects repeated --scope flags.
type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func cmdVerify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	project := fs.String("project", ".", "project repo directory")
	task := fs.String("task", "", "task id")
	base := fs.String("base", "", "base commit, full 40-char SHA (the commit the task branched from)")
	head := fs.String("head", "", "head commit, full 40-char SHA (task branch tip)")
	cache := fs.String("cache", "", "verdict cache dir (empty disables; must not be writable by command code)")
	logs := fs.String("logs", "", "command log dir (empty discards output)")
	asJSON := fs.Bool("json", false, "print the verdict as JSON")
	allowNew := fs.Bool("allow-new-protected", false, "allow the task to add files matching protected globs (set from the task sidecar)")
	var scope multiFlag
	fs.Var(&scope, "scope", "writable path glob for the task (repeatable; omit for unrestricted)")
	if err := fs.Parse(args); err != nil {
		return exitError
	}
	if *task == "" || *base == "" || *head == "" {
		fmt.Fprintln(os.Stderr, "nr verify: --task, --base and --head are required")
		return exitError
	}

	// nil scope (no --scope flag) means unrestricted.
	var scopeArg []string
	if len(scope) > 0 {
		scopeArg = scope
	}
	repo := gitx.Repo{Dir: *project}
	// SIGINT/SIGTERM cancel the run; deferred cleanup (export dir, HOME, and
	// command process groups) then still runs, instead of leaking.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	v, err := verify.Run(ctx, verify.Options{
		Repo: repo, Task: *task, Base: *base, Head: *head,
		Scope: scopeArg, AllowNewProtected: *allowNew,
		CacheDir: *cache, LogDir: *logs,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "nr verify: could not verify:", err)
		return exitError
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(v); err != nil {
			fmt.Fprintln(os.Stderr, "nr verify: encode:", err)
			return exitError
		}
	} else {
		printHuman(v)
	}
	if v.Passed() {
		return exitPass
	}
	return exitFail
}

func printHuman(v verify.Verdict) {
	fmt.Printf("task %s  %s..%s  tree %s  cache_hit=%v\n", v.Task, short(v.BaseSHA), short(v.HeadSHA), short(v.TreeSHA), v.CacheHit)
	for _, g := range v.Gates {
		line := fmt.Sprintf("  [%-4s] %s", strings.ToUpper(string(g.Status)), g.Name)
		if g.Detail != "" {
			line += " — " + g.Detail
		}
		fmt.Println(line)
	}
	if v.Unrestricted {
		fmt.Println("  note: scope unrestricted (no --scope given)")
	}
	fmt.Printf("result: %s\n", strings.ToUpper(v.Result))
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func cmdReplay(args []string) int {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	logPath := fs.String("log", "", "events.jsonl path")
	statePath := fs.String("state", "", "state.json path")
	check := fs.Bool("check", false, "exit 1 if replayed statuses differ from state.json")
	if err := fs.Parse(args); err != nil {
		return exitError
	}
	if *logPath == "" {
		fmt.Fprintln(os.Stderr, "nr replay: --log is required")
		return exitError
	}
	evs, err := events.ReadFile(*logPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nr replay: read log:", err)
		return exitError
	}
	replayed, err := events.TaskStatuses(evs)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nr replay:", err)
		return exitError
	}
	if !*check {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(replayed)
		return exitPass
	}
	if *statePath == "" {
		fmt.Fprintln(os.Stderr, "nr replay: --state is required with --check")
		return exitError
	}
	b, err := os.ReadFile(filepath.Clean(*statePath))
	if err != nil {
		fmt.Fprintln(os.Stderr, "nr replay: read state:", err)
		return exitError
	}
	recorded := map[string]string{}
	if err := json.Unmarshal(b, &recorded); err != nil {
		fmt.Fprintln(os.Stderr, "nr replay: parse state (expects flat task->status object):", err)
		return exitError
	}
	if d := events.Diff(replayed, recorded); d != "" {
		fmt.Println("mismatch:", d)
		return exitFail
	}
	fmt.Println("ok: replayed statuses match state")
	return exitPass
}
