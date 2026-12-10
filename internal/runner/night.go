package runner

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
	"github.com/MaxwellIsaacs/gosplan/internal/reconcile"
	"github.com/MaxwellIsaacs/gosplan/internal/resources"
	"github.com/MaxwellIsaacs/gosplan/internal/spec"
	"github.com/MaxwellIsaacs/gosplan/internal/verify"
)

// NightOptions are the `gosplan run` policy keys of OPERATION_STAMINA (night
// shift). The operation's base commit declares and validates them; each of
// its tasks implements the behaviour of its own keys. Every default below
// is a policy value with its basis, or an existing constant given a name.
type NightOptions struct {
	// Resource admission.
	VerifySlots     int           // --verify-slots
	MemReserve      int64         // --mem-reserve, bytes
	MemQuantile     float64       // --mem-quantile
	ProgressTimeout time.Duration // --progress-timeout

	// Parks and halts.
	DiskSoftFloor    int64         // --disk-soft-floor, bytes; 0 = twice MinFreeDisk
	InfraBackoffBase time.Duration // --infra-backoff-base
	InfraBackoffCap  time.Duration // --infra-backoff-cap
	InfraBudget      int           // --infra-budget
	MaxPark          time.Duration // --max-park

	// Answers on a live run. AnswerWait 0 means "do not wait": a library
	// caller that sets nothing keeps the behaviour before the operation.
	// `gosplan run` supplies DefaultAnswerWait when neither --answer-wait
	// nor GOSPLAN_ANSWER_WAIT is given. AnswerWaitRule is "run" when the
	// operator gave the value, "default" otherwise.
	AnswerWait     time.Duration            // --answer-wait
	AnswerWaitRule string                   // "run" | "default" | "" (= "default")
	AnswerWaitKind map[string]time.Duration // --answer-wait-kind KIND=DURATION

	// Notifications.
	NotifyCmd     string        // --notify-cmd
	NotifyAfter   time.Duration // --notify-after
	NotifyTimeout time.Duration // --notify-timeout
}

// DefaultAnswerWait is `gosplan run`'s answer wait when the operator gives
// none: 12 hours (Max, 2026-12-08: "if you aren't on your phone at 3am you
// might be at 3pm").
const DefaultAnswerWait = 12 * time.Hour

// NightDefaults are the defaults of the night-shift keys.
var NightDefaults = NightOptions{
	// Policy. Basis: on the 7.5 GB, 4-core host OPERATION_TOUCHSTONE ran on,
	// a second concurrent verify (each one the project's whole suite) made
	// task 1.c's first verify time out; workers mostly wait on the API.
	VerifySlots: 1,
	// Policy: what the operator keeps for himself. No observed basis; on
	// that host MemAvailable was 4.0 GiB of 7.5 with no run going
	// (2026-12-08).
	MemReserve: 1 << 30,
	// The quantile the budget governor already uses for its estimates.
	MemQuantile: 0.9,
	// The reconciler's existing no_progress bound, now a named key.
	ProgressTimeout: 2 * time.Minute,
	// The backoff the retry path already uses (core.BaseRetryDelay,
	// core.MaxRetryDelay).
	InfraBackoffBase: 10 * time.Second,
	InfraBackoffCap:  5 * time.Minute,
	// The reconciler's existing bound on consecutive infrastructure
	// failures, now a named key.
	InfraBudget: 10,
	// Policy: a park only a human can end is given the answer wait's 12
	// hours before the run halts.
	MaxPark: 12 * time.Hour,
	// Policy, no observed basis.
	NotifyAfter:   10 * time.Minute,
	NotifyTimeout: 30 * time.Second,
}

// withDefaults fills the zero fields of n (AnswerWait excepted: its zero is
// meaningful) and validates the rest. minFree is the run's --min-free-disk.
func (n NightOptions) withDefaults(minFree int64) (NightOptions, error) {
	d := NightDefaults
	if n.VerifySlots <= 0 {
		n.VerifySlots = d.VerifySlots
	}
	if n.MemReserve <= 0 {
		n.MemReserve = d.MemReserve
	}
	if n.MemQuantile == 0 {
		n.MemQuantile = d.MemQuantile
	}
	if n.MemQuantile < 0 || n.MemQuantile > 1 {
		return n, fmt.Errorf("--mem-quantile must be above 0 and at most 1, got %v", n.MemQuantile)
	}
	dur := func(v *time.Duration, def time.Duration) {
		if *v <= 0 {
			*v = def
		}
	}
	dur(&n.ProgressTimeout, d.ProgressTimeout)
	dur(&n.InfraBackoffBase, d.InfraBackoffBase)
	dur(&n.InfraBackoffCap, d.InfraBackoffCap)
	dur(&n.MaxPark, d.MaxPark)
	dur(&n.NotifyAfter, d.NotifyAfter)
	dur(&n.NotifyTimeout, d.NotifyTimeout)
	if n.InfraBackoffCap < n.InfraBackoffBase {
		return n, fmt.Errorf("--infra-backoff-cap (%s) is below --infra-backoff-base (%s)", n.InfraBackoffCap, n.InfraBackoffBase)
	}
	if n.InfraBudget <= 0 {
		n.InfraBudget = d.InfraBudget
	}
	if n.DiskSoftFloor <= 0 {
		// The preflight already warns under twice the floor.
		n.DiskSoftFloor = 2 * minFree
	}
	if n.DiskSoftFloor < minFree {
		return n, fmt.Errorf("--disk-soft-floor is below --min-free-disk: the run would halt before it parks")
	}
	if n.AnswerWait < 0 {
		return n, fmt.Errorf("--answer-wait must be 0 or more, got %s", n.AnswerWait)
	}
	if n.AnswerWaitRule == "" {
		n.AnswerWaitRule = "default"
	}
	for k, v := range n.AnswerWaitKind {
		if !slices.Contains(reconcile.BlockKinds, k) {
			return n, fmt.Errorf("--answer-wait-kind: unknown kind %q (want one of %s)", k, strings.Join(reconcile.BlockKinds, ", "))
		}
		if v < 0 {
			return n, fmt.Errorf("--answer-wait-kind %s: must be 0 or more, got %s", k, v)
		}
	}
	return n, nil
}

// nightConfig is the reconciler's view of the night-shift keys.
func nightConfig(opt Options, sp *spec.Spec) reconcile.NightConfig {
	n := opt.Night
	c := reconcile.NightConfig{
		StateDir:    opt.StateDir,
		VerifySlots: n.VerifySlots, MemReserve: n.MemReserve, MemQuantile: n.MemQuantile, ProgressTimeout: n.ProgressTimeout,
		DiskSoftFloor: n.DiskSoftFloor, InfraBackoffBase: n.InfraBackoffBase, InfraBackoffCap: n.InfraBackoffCap,
		InfraBudget: n.InfraBudget, MaxPark: n.MaxPark, Stderr: opt.Stderr,
		AnswerWait: n.AnswerWait, AnswerWaitRule: n.AnswerWaitRule, AnswerWaitKind: n.AnswerWaitKind,
	}
	c.GateKeys = gateKeys
	if sp != nil {
		for _, t := range sp.Tasks {
			if t.HasAnswerWait {
				if c.AnswerWaitTask == nil {
					c.AnswerWaitTask = map[string]time.Duration{}
				}
				c.AnswerWaitTask[t.ID] = t.AnswerWait
			}
		}
	}
	return c
}

// gateKeys are the project's gate commands at base, as peaks.jsonl names
// them: "cmd:<name>" and the SHA-256 of the shell text (resources.CmdSHA256,
// which internal/verify/exec.go also uses).
func gateKeys(project, base string) ([]resources.GateKey, error) {
	cfg, err := verify.LoadConfig(gitx.Repo{Dir: project}, base)
	if err != nil {
		return nil, err
	}
	var keys []resources.GateKey
	for _, c := range cfg.Commands() {
		keys = append(keys, resources.GateKey{Gate: "cmd:" + c.Name, CmdSHA256: resources.CmdSHA256(c.Shell)})
	}
	return keys, nil
}
