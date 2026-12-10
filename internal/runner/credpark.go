package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
	"github.com/MaxwellIsaacs/gosplan/internal/state"
	"github.com/MaxwellIsaacs/gosplan/internal/window"
)

// credPark is the reconciler's LaunchReady for a sandboxed run with
// --sandbox-credential token. A credentials-file token with less life left
// than --sandbox-token-min-life is the operator's token running out
// (.credentials.json rotates when Claude Code refreshes it), nothing a task
// did: instead of letting launches fail to start and spend the task's
// attempts, new attempts wait (the task stays pending, no attempt row) and
// the source is re-read every --sandbox-credential-recheck.
//
// A launch that passed this gate and still fails in the launcher (the token
// crossed the threshold in between) keeps the start_failed path.
type credPark struct {
	co      sandbox.CredOptions // Refresh nil: no refresh inside the dispatch path
	refresh func(ctx context.Context) error
	ctx     context.Context // bounds the background refreshes
	recheck time.Duration
	stderr  io.Writer

	mu          sync.Mutex
	parked      bool      // the last answer was "not ready"
	announced   bool      // the operator line was printed (once per run)
	lastRefresh time.Time // when the last background refresh started
	refreshing  bool
	refreshes   int    // background refreshes started (tests)
	lastRefErr  string // text of the last refresh failure printed (each new one once)
}

func newCredPark(ctx context.Context, co sandbox.CredOptions, refresh func(context.Context) error, recheck time.Duration, stderr io.Writer) *credPark {
	co.Refresh = nil
	if stderr == nil {
		stderr = io.Discard
	}
	return &credPark{co: co, refresh: refresh, ctx: ctx, recheck: recheck, stderr: stderr}
}

// credRefresh is the refresher the sandbox launcher uses: the operator's own
// claude, once, to refresh .credentials.json.
func credRefresh(opt Options, runDir string, store *state.Store) func(context.Context) error {
	return func(ctx context.Context) error {
		p := window.Prober{ClaudeBin: opt.Claude, Env: filterEnv(os.Environ()), Dir: probeDir(opt, runDir), Now: store.Now}
		_, err := p.Probe(ctx, store)
		return err
	}
}

// ready re-reads the credential source each time it is asked.
func (p *credPark) ready(now time.Time) (bool, time.Time, string) {
	co := p.co
	co.Now = func() time.Time { return now }
	c, err := sandbox.ResolveCredential(context.Background(), co)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err == nil {
		if p.parked {
			p.parked = false
			fmt.Fprintf(p.stderr, "gosplan run: sandbox credential: %s appeared; resuming\n", p.describe(c))
		}
		return true, time.Time{}, ""
	}
	retryAt := now.Add(p.recheck)
	why := p.why(err)
	p.parked = true
	if !p.announced {
		p.announced = true
		// The one place the operator fix is said: ExpiringError's own text
		// also names it and must not be embedded here.
		fmt.Fprintf(p.stderr, "gosplan run: sandbox credential: %s: new attempts wait (none is spent) and the source is re-read every %s; "+
			"to end this for good run \"claude setup-token\" once and export CLAUDE_CODE_OAUTH_TOKEN in the shell that launches gosplan\n",
			why, p.recheck)
	}
	if p.refresh != nil && !p.refreshing && (p.lastRefresh.IsZero() || now.Sub(p.lastRefresh) >= p.recheck) {
		p.lastRefresh, p.refreshing = now, true
		p.refreshes++
		ro := p.co
		ro.Refresh = p.refresh
		go func() {
			err := sandbox.RefreshFile(p.ctx, ro)
			p.mu.Lock()
			p.refreshing = false
			// A failing refresh (revoked token, no network) repeats every
			// recheck: say each distinct failure once, not every minute.
			if err != nil && err.Error() != p.lastRefErr && p.ctx.Err() == nil {
				p.lastRefErr = err.Error()
				fmt.Fprintf(p.stderr, "gosplan run: %v (still waiting; the run ends by itself after --max-park)\n", err)
			}
			p.mu.Unlock()
		}()
	}
	return false, retryAt, why
}

// why is the refusal, without any text that names the operator fix.
func (p *credPark) why(err error) string {
	var exp *sandbox.ExpiringError
	if errors.As(err, &exp) {
		return fmt.Sprintf("the access token expires at %s, less than --sandbox-token-min-life %s away",
			exp.ExpiresAt.UTC().Format(time.RFC3339), exp.MinLife)
	}
	return fmt.Sprintf("no credential to launch with (%v)", err)
}

// describe names the credential that ended a park.
func (p *credPark) describe(c sandbox.Credential) string {
	if exp, err := sandbox.FileExpiry(p.co); err == nil && strings.HasPrefix(c.Source, "file:") {
		return "a token valid until " + exp.UTC().Format(time.RFC3339)
	}
	return "a credential (" + c.Source + ")"
}
