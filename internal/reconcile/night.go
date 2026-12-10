package reconcile

import (
	"io"
	"strings"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/resources"
)

// NightConfig holds the policy keys of OPERATION_STAMINA (night shift):
// resource admission, parks instead of halts, and answers on a live run.
// The base commit of the operation declares the keys and fills them from
// `gosplan run`'s flags (internal/runner/night.go); each task of the
// operation implements the behaviour of its own keys. A zero field means
// "this behaviour is off" (the behaviour before the operation), so a
// Config built by a test without them is unchanged.
type NightConfig struct {
	// StateDir is the run's state directory (the parent of runs/ and
	// worktrees/): where the per-project peak-memory history lives.
	StateDir string

	// Resource admission.
	VerifySlots     int           // most verifies plus merge/tip gate runs in flight; 0 = no separate cap
	MemReserve      int64         // bytes of MemAvailable kept free of gosplan's starts; 0 = no memory admission
	MemQuantile     float64       // quantile of a gate's recorded peaks that a start reserves
	ProgressTimeout time.Duration // copied into Config.ProgressTimeout when > 0

	// GateKeys names the project's gate commands at a base commit (the gate
	// as a verdict names it and the SHA-256 of its shell text), asked once
	// per run. nil, or an error: no verify or gate run has a known need.
	GateKeys func(project, baseSHA string) ([]resources.GateKey, error)
	// MemAvailable reads MemAvailable in bytes (nil = /proc/meminfo, read on
	// every decision). A test replaces it.
	MemAvailable func() (int64, error)

	// Parks and halts.
	DiskSoftFloor    int64         // bytes; under it the run parks (kind disk); 0 = no soft floor
	InfraBackoffBase time.Duration // first backoff after an infrastructure or could-not-verify failure; 0 = no backoff
	InfraBackoffCap  time.Duration // longest backoff
	InfraBudget      int           // consecutive infrastructure failures that halt the run; 0 = Config.MaxInfraFailures
	MaxPark          time.Duration // a disk, memory or credential park this long halts the run; 0 = never

	// Stderr receives the operator lines of parks (nil = os.Stderr).
	Stderr io.Writer

	// Answers on a live run. AnswerWait is the run-wide wait (0 = a blocked
	// task ends the run as before); AnswerWaitKind overrides it per block
	// kind (BlockKinds); AnswerWaitTask per task (the sidecar's answer_wait).
	// AnswerWaitRule names where AnswerWait came from: "run" (the flag or
	// GOSPLAN_ANSWER_WAIT) or "default".
	AnswerWait     time.Duration
	AnswerWaitRule string
	AnswerWaitKind map[string]time.Duration
	AnswerWaitTask map[string]time.Duration
}

// BlockKinds are the kinds of block an answer-wait rule can name.
var BlockKinds = []string{"question", "merge_gate", "verify_error", "infrastructure", "merge_conflict", "prompt", "other"}

// BlockKind classifies a task's blocked_reason by its prefix. A reason this
// function does not know (a budget breaker's, say) is "other".
func BlockKind(blockedReason string) string {
	for _, k := range []struct{ prefix, kind string }{
		{"GOSPLAN_BLOCKED:", "question"},
		{"merge_gate:", "merge_gate"},
		{"could not verify:", "verify_error"},
		{"infrastructure:", "infrastructure"},
		{"merge conflict preparing worktree:", "merge_conflict"},
		{"prompt:", "prompt"},
	} {
		if strings.HasPrefix(blockedReason, k.prefix) {
			return k.kind
		}
	}
	return "other"
}

// AnswerWaitFor is the answer-wait rule: how long a run waits for the
// operator's answer to task, blocked with blockedReason, and which rule
// said so. The most specific rule wins: the task's sidecar ("task"), then
// the block's kind ("kind:<kind>"), then the run-wide value (n.AnswerWaitRule:
// "run" or "default"). 0 means the run does not wait for this block. It is
// a pure function, shared by the reconciler (the wait itself) and the
// notifier (the deadline it tells the operator).
func AnswerWaitFor(n NightConfig, task, blockedReason string) (wait time.Duration, rule string) {
	if d, ok := n.AnswerWaitTask[task]; ok {
		return d, "task"
	}
	kind := BlockKind(blockedReason)
	if d, ok := n.AnswerWaitKind[kind]; ok {
		return d, "kind:" + kind
	}
	rule = n.AnswerWaitRule
	if rule == "" {
		rule = "default"
	}
	return n.AnswerWait, rule
}
