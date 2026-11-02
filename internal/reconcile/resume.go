package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"forgejo.local/max/nightrunner/internal/core"
	"forgejo.local/max/nightrunner/internal/events"
	"forgejo.local/max/nightrunner/internal/state"
)

var integrationSHARe = regexp.MustCompile(`integration_sha=(\S+)`)

// logFacts is what the event log says, independent of nr.db.
type logFacts struct {
	statuses       map[string]string // replayed task statuses
	integrationSHA string            // last integration_sha in a run_finished reason
	launchBase     map[string]string // task -> base_sha of its last launch event
}

func readLog(path, run string) (logFacts, error) {
	f := logFacts{launchBase: map[string]string{}}
	evs, err := events.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		f.statuses = map[string]string{}
		return f, nil
	}
	if err != nil {
		return f, err
	}
	var mine []events.Event
	for _, ev := range evs {
		if ev.Run == run {
			mine = append(mine, ev)
		}
	}
	if f.statuses, err = events.TaskStatuses(mine); err != nil {
		return f, err
	}
	for _, ev := range mine {
		switch ev.Type {
		case events.RunFinished:
			var d events.RunFinishedData
			if json.Unmarshal(ev.Data, &d) == nil {
				if m := integrationSHARe.FindStringSubmatch(d.Reason); m != nil {
					f.integrationSHA = m[1]
				}
			}
		case events.Launch:
			var d events.LaunchData
			if json.Unmarshal(ev.Data, &d) == nil && d.BaseSHA != "" {
				f.launchBase[ev.Task] = d.BaseSHA
			}
		}
	}
	return f, nil
}

// resumeChecks runs before a resumed run trusts anything in nr.db: the
// event log must replay to the DB's task statuses, the integration tip must
// agree between the DB, the log and the branch, and each task's recorded
// base must match the base its last launch event names. Returns a halt
// reason, or "".
func (r *Reconciler) resumeChecks(ctx context.Context) (string, error) {
	f, err := readLog(r.cfg.EventLog, r.cfg.Run)
	if err != nil {
		return fmt.Sprintf("%s: read %s: %v", ReasonInconsistent, r.cfg.EventLog, err), nil
	}
	m := r.snapshot()
	if d := events.Diff(f.statuses, m.statuses()); d != "" {
		return fmt.Sprintf("%s: events.jsonl does not replay to nr.db: %s", ReasonInconsistent, d), nil
	}
	if f.integrationSHA != m.run.IntegrationSHA {
		return fmt.Sprintf("%s: runs row %s: integration_sha db=%q, events.jsonl=%q", ReasonTampered, m.run.ID,
			m.run.IntegrationSHA, f.integrationSHA), nil
	}
	if m.run.IntegrationSHA != "" {
		got, err := r.cfg.Workspace.Head(ctx, r.cfg.Project, m.run.IntegrationBranch)
		if err != nil || got != m.run.IntegrationSHA {
			return fmt.Sprintf("%s: integration branch %s is at %q (%v), the run recorded %s", ReasonTampered,
				m.run.IntegrationBranch, got, err, m.run.IntegrationSHA), nil
		}
	}
	for _, t := range m.rows() {
		if lb := f.launchBase[t.ID]; lb != "" && lb != t.BaseSHA {
			return fmt.Sprintf("%s: tasks row %s: base_sha db=%q, last launch event=%q", ReasonTampered, t.ID, t.BaseSHA, lb), nil
		}
	}
	return "", nil
}

// loadResume fills memory's attempt refs from the DB and verifies every
// passed task again, by SHA, before the run continues: the recorded pass is
// not trusted. The base is recomputed from the run base and the (re-verified)
// dep heads and must equal the recorded one. `nr verify` is run without
// --cache, so no cached verdict is consulted. Returns a halt reason, or "".
func (r *Reconciler) loadResume(ctx context.Context) (string, error) {
	m := r.snapshot()
	for _, t := range m.rows() {
		if t.Status != core.StatusRunning && t.Status != core.StatusVerifying && t.Status != core.StatusPassed {
			continue
		}
		att, ok, err := r.cfg.Store.LatestAttempt(ctx, r.cfg.Run, t.ID)
		if err != nil {
			return "", err
		}
		// A running task's attempt is recovered only while it is open; an
		// ended one (finished as killed by an abort) just takes the retry path.
		if ok && (t.Status != core.StatusRunning || att.EndedAt.IsZero()) {
			m.attempt[t.ID] = core.AttemptRef{Run: r.cfg.Run, Task: t.ID, Attempt: att.N, AttemptID: att.ID}
		}
	}
	confirmed := map[string]bool{}
	for progress := true; progress; {
		progress = false
		for _, t := range m.rows() {
			if t.Status != core.StatusPassed || confirmed[t.ID] {
				continue
			}
			ready := true
			for _, d := range t.Deps {
				ready = ready && confirmed[d]
			}
			if !ready {
				continue
			}
			reason, err := r.reverify(ctx, m, t)
			if err != nil || reason != "" {
				return reason, err
			}
			confirmed[t.ID], progress = true, true
		}
	}
	for _, t := range m.rows() {
		if t.Status == core.StatusPassed && !confirmed[t.ID] {
			return fmt.Sprintf("%s: task %s is passed but a dependency is not", ReasonTampered, t.ID), nil
		}
	}
	r.stateMu.Lock()
	r.mem.attempt, r.mem.verdicts = m.attempt, m.verdicts
	r.stateMu.Unlock()
	return "", nil
}

func (r *Reconciler) reverify(ctx context.Context, m *memState, t state.TaskRow) (string, error) {
	base, err := r.computeBase(ctx, m, t)
	if err != nil {
		return fmt.Sprintf("%s: task %s: recompute base: %v", ReasonInconsistent, t.ID, err), nil
	}
	if base != t.BaseSHA {
		return fmt.Sprintf("%s: tasks row %s: base_sha db=%q, recomputed %q", ReasonTampered, t.ID, t.BaseSHA, base), nil
	}
	ref, ok := m.attempt[t.ID]
	att, aok, err := r.cfg.Store.LatestAttempt(ctx, r.cfg.Run, t.ID)
	if err != nil {
		return "", err
	}
	if !ok || !aok || att.VerdictResult != "pass" || att.HeadSHA != t.HeadSHA {
		return fmt.Sprintf("%s: task %s is passed but its latest attempt has no pass verdict for head %q", ReasonTampered, t.ID, t.HeadSHA), nil
	}
	req := core.VerifyRequest{
		Project: r.cfg.Project, Run: r.cfg.Run, Task: t.ID, Attempt: ref.Attempt,
		Base: base, Head: t.HeadSHA, Scope: t.Scope, AllowNewProtected: t.AllowNewProtected,
		EventLog: r.cfg.EventLog,
		LogsDir:  filepath.Join(r.cfg.RunDir, "verify-logs", t.ID, fmt.Sprintf("%d-resume", ref.Attempt)),
	}
	out, verr := r.cfg.Verifier.Verify(ctx, req)
	kind := classify(out, verr)
	if kind == verdictPass {
		if err := verdictNames(out.VerdictJSON, base, t.HeadSHA); err != nil {
			kind, out.Detail = verdictError, err.Error()
		}
	}
	switch kind {
	case verdictPass:
		m.verdicts[t.ID] = verdictMem{attempt: ref.Attempt, result: "pass", base: base, head: t.HeadSHA, tree: out.TreeSHA}
		return "", nil
	case verdictFail:
		return fmt.Sprintf("%s: task %s is recorded passed, but re-verifying %s..%s fails: %v", ReasonTampered, t.ID,
			short(base), short(t.HeadSHA), out.FailedGates), nil
	}
	detail := out.Detail
	if verr != nil {
		detail = verr.Error()
	}
	return fmt.Sprintf("%s: task %s is recorded passed, but %s..%s could not be re-verified: %s", ReasonInconsistent, t.ID,
		short(base), short(t.HeadSHA), firstLine(detail)), nil
}

// selfCheck is `nr replay --check` run in-process at the end of the run,
// plus the integration tip: the DB must still equal memory, the event log
// must replay to memory's statuses, and the branch and the log must name
// the tip this process produced. Returns a halt reason, or "".
func (r *Reconciler) selfCheck(ctx context.Context) string {
	if err := r.flush(ctx); err != nil {
		return fmt.Sprintf("%s: flush events: %v", ReasonInconsistent, err)
	}
	m := r.snapshot()
	run, err := r.cfg.Store.GetRun(ctx, r.cfg.Run)
	if err != nil {
		return fmt.Sprintf("%s: read run: %v", ReasonInconsistent, err)
	}
	tasks, err := r.cfg.Store.ListTasks(ctx, r.cfg.Run)
	if err != nil {
		return fmt.Sprintf("%s: read tasks: %v", ReasonInconsistent, err)
	}
	if d := m.diff(run, tasks); d != "" {
		return ReasonTampered + ": " + d
	}
	f, err := readLog(r.cfg.EventLog, r.cfg.Run)
	if err != nil {
		return fmt.Sprintf("%s: read %s: %v", ReasonInconsistent, r.cfg.EventLog, err)
	}
	if d := events.Diff(f.statuses, m.statuses()); d != "" {
		return fmt.Sprintf("%s: events.jsonl replay: %s", ReasonInconsistent, d)
	}
	if tip := m.run.IntegrationSHA; tip != "" {
		if f.integrationSHA != tip {
			return fmt.Sprintf("%s: events.jsonl names integration tip %q, the run produced %s", ReasonInconsistent, f.integrationSHA, tip)
		}
		got, err := r.cfg.Workspace.Head(ctx, r.cfg.Project, m.run.IntegrationBranch)
		if err != nil || got != tip {
			return fmt.Sprintf("%s: integration branch %s is at %q (%v), the run produced %s", ReasonInconsistent,
				m.run.IntegrationBranch, got, err, tip)
		}
	}
	return ""
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
