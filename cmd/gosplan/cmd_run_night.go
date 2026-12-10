package main

import (
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/runner"
)

// answerWaitEnv sets --answer-wait's default when the flag is absent, as
// GOSPLAN_SANDBOX does for --sandbox: test suites and wrappers whose runs
// must end as soon as only blocked work is left set it to 0.
const answerWaitEnv = "GOSPLAN_ANSWER_WAIT"

// memReserveEnv sets --mem-reserve's default when the flag is absent. Test
// suites set it to 1 (byte): their gates need megabytes, and the 1 GiB
// policy reserve would refuse their starts on a busy 7.5 GB host, where a
// timing-bounded test then fails on a memory park it did not ask for.
const memReserveEnv = "GOSPLAN_MEM_RESERVE"

// kindWaits is the repeatable --answer-wait-kind KIND=DURATION.
type kindWaits map[string]time.Duration

func (k kindWaits) String() string { return "" }
func (k kindWaits) Set(v string) error {
	kind, val, ok := strings.Cut(v, "=")
	if !ok || kind == "" {
		return fmt.Errorf("want KIND=DURATION, e.g. question=1h")
	}
	d, err := time.ParseDuration(val)
	if err != nil {
		return fmt.Errorf("%s: %v", kind, err)
	}
	k[kind] = d
	return nil
}

// nightFlags declares the night-shift policy flags of `gosplan run`
// (OPERATION_STAMINA; runner.NightOptions has each default's basis). The
// returned function is called after fs.Parse.
func nightFlags(fs *flag.FlagSet, o *runner.Options) func(getenv func(string) string) error {
	n, d := &o.Night, runner.NightDefaults
	fs.IntVar(&n.VerifySlots, "verify-slots", d.VerifySlots, "most verifies plus merge and tip gate runs in flight at once; a task waiting for a slot holds no --max-parallel slot (policy)")
	memReserve := sizeFlag(d.MemReserve)
	fs.Var(&memReserve, "mem-reserve", "SIZE of MemAvailable a start must leave free, on top of what it is expected to use; a refused start waits as a memory park (policy; e.g. 1G; $"+memReserveEnv+" sets the default)")
	fs.Float64Var(&n.MemQuantile, "mem-quantile", d.MemQuantile, "quantile of a gate's recorded peak memory that a start reserves (policy)")
	fs.DurationVar(&n.ProgressTimeout, "progress-timeout", d.ProgressTimeout, "a task stuck this long with nothing running, verifying, waiting or parked halts the run no_progress (policy)")
	var soft sizeFlag
	fs.Var(&soft, "disk-soft-floor", "SIZE: under this much free space the run starts nothing new and waits (default: twice --min-free-disk)")
	fs.DurationVar(&n.InfraBackoffBase, "infra-backoff-base", d.InfraBackoffBase, "first wait after a failed launch or a could-not-verify result; doubles per consecutive failure (policy)")
	fs.DurationVar(&n.InfraBackoffCap, "infra-backoff-cap", d.InfraBackoffCap, "longest such wait (policy)")
	fs.IntVar(&n.InfraBudget, "infra-budget", d.InfraBudget, "consecutive failed launches that halt the run infrastructure (policy)")
	fs.DurationVar(&n.MaxPark, "max-park", d.MaxPark, "a disk, memory or credential park this long halts the run (policy)")
	fs.DurationVar(&n.AnswerWait, "answer-wait", runner.DefaultAnswerWait, "how long a run with only blocked work left waits for an answer (gosplan unblock) before it ends; 0 = do not wait ($"+answerWaitEnv+" sets the default)")
	kinds := kindWaits{}
	fs.Var(kinds, "answer-wait-kind", "KIND=DURATION: the answer wait for one kind of block (question, merge_gate, verify_error, infrastructure, merge_conflict, prompt, other; repeatable)")
	fs.StringVar(&n.NotifyCmd, "notify-cmd", "", "PROG: run for every notification with the headline and body as arguments and the gosplan.notify/v1 JSON on stdin (no shell)")
	fs.DurationVar(&n.NotifyAfter, "notify-after", d.NotifyAfter, "notify when a park has lasted this long (policy)")
	fs.DurationVar(&n.NotifyTimeout, "notify-timeout", d.NotifyTimeout, "stop a --notify-cmd that runs longer than this (policy)")
	return func(getenv func(string) string) error {
		reserveGiven := false
		fs.Visit(func(f *flag.Flag) { reserveGiven = reserveGiven || f.Name == "mem-reserve" })
		if v := getenv(memReserveEnv); v != "" && !reserveGiven {
			if err := memReserve.Set(v); err != nil {
				return fmt.Errorf("%s: %v", memReserveEnv, err)
			}
		}
		n.MemReserve, n.DiskSoftFloor = int64(memReserve), int64(soft)
		if len(kinds) > 0 {
			n.AnswerWaitKind = kinds
		}
		given := false
		fs.Visit(func(f *flag.Flag) { given = given || f.Name == "answer-wait" })
		switch v := getenv(answerWaitEnv); {
		case given:
			n.AnswerWaitRule = "run"
		case v != "":
			dur, err := time.ParseDuration(v)
			if err != nil && v != "0" {
				return fmt.Errorf("%s: %v", answerWaitEnv, err)
			}
			n.AnswerWait, n.AnswerWaitRule = dur, "run"
		default:
			n.AnswerWaitRule = "default"
		}
		if n.AnswerWait < 0 {
			return fmt.Errorf("--answer-wait must be 0 or more, got %s", n.AnswerWait)
		}
		return nil
	}
}
