package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
)

// lockedBuf is a goroutine-safe stderr.
type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func writeCredFile(t *testing.T, dir, tok string, exp time.Time) {
	t.Helper()
	b := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":%q,"refreshToken":"r","expiresAt":%d}}`, tok, exp.UnixMilli())
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(b), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCredParkWaitsRefreshesAndResumes(t *testing.T) {
	dir := t.TempDir()
	t0 := time.Now()
	writeCredFile(t, dir, "tok-secret-1", t0.Add(10*time.Minute))
	var refreshes atomic.Int32
	refresh := func(ctx context.Context) error { refreshes.Add(1); return nil }
	var errBuf lockedBuf
	co := sandbox.CredOptions{Mode: "token", Getenv: func(string) string { return "" }, ClaudeDir: dir, MinLife: 30 * time.Minute}
	p := newCredPark(context.Background(), co, refresh, time.Minute, &errBuf)

	ok, retryAt, why := p.ready(t0)
	if ok || !retryAt.Equal(t0.Add(time.Minute)) || !strings.Contains(why, "expires at") {
		t.Fatalf("short token: ready=%v retryAt=%v why=%q", ok, retryAt, why)
	}
	if ok, _, _ := p.ready(t0.Add(10 * time.Second)); ok {
		t.Fatal("still short: ready")
	}
	waitRefreshIdle(t, p)
	if n := p.started(); n != 1 {
		t.Errorf("%d refreshes started within one recheck period, want 1", n)
	}
	if ok, _, _ := p.ready(t0.Add(61 * time.Second)); ok {
		t.Fatal("still short: ready")
	}
	waitRefreshIdle(t, p)
	if n := p.started(); n != 2 {
		t.Errorf("%d refreshes started after a second recheck period, want 2", n)
	}
	if got := refreshes.Load(); got != 2 {
		t.Errorf("refresh ran %d times, want 2", got)
	}

	// The file rotates: the next check re-reads it and is ready.
	writeCredFile(t, dir, "tok-secret-2", t0.Add(2*time.Hour))
	if ok, _, _ := p.ready(t0.Add(70 * time.Second)); !ok {
		t.Fatal("fresh token: not ready")
	}
	if ok, _, _ := p.ready(t0.Add(80 * time.Second)); !ok {
		t.Fatal("fresh token: not ready")
	}
	out := errBuf.String()
	if n := strings.Count(out, "claude setup-token"); n != 1 {
		t.Errorf("operator fix stated %d times, want 1:\n%s", n, out)
	}
	if n := strings.Count(out, "--sandbox-token-min-life 30m0s away: new attempts wait (none is spent)"); n != 1 {
		t.Errorf("operator line printed %d times, want 1:\n%s", n, out)
	}
	if n := strings.Count(out, "appeared; resuming"); n != 1 || !strings.Contains(out, "a token valid until "+t0.Add(2*time.Hour).UTC().Format(time.RFC3339)) {
		t.Errorf("resume line:\n%s", out)
	}
	if strings.Contains(out, "tok-secret") {
		t.Errorf("a token reached stderr:\n%s", out)
	}
	// A second park in the same run does not repeat the fix.
	writeCredFile(t, dir, "tok-secret-3", t0.Add(5*time.Minute))
	if ok, _, _ := p.ready(t0.Add(90 * time.Second)); ok {
		t.Fatal("short again: ready")
	}
	waitRefreshIdle(t, p)
	if n := strings.Count(errBuf.String(), "claude setup-token"); n != 1 {
		t.Errorf("operator fix stated %d times after a second park, want 1", n)
	}
}

func TestCredParkUnreadableFileWaits(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(`{"claudeAiOauth":`), 0o600); err != nil {
		t.Fatal(err)
	}
	co := sandbox.CredOptions{Mode: "token", Getenv: func(string) string { return "" }, ClaudeDir: dir, MinLife: 30 * time.Minute}
	p := newCredPark(context.Background(), co, nil, 2*time.Minute, nil)
	now := time.Now()
	if ok, retryAt, _ := p.ready(now); ok || !retryAt.Equal(now.Add(2*time.Minute)) {
		t.Fatalf("file mid-rotation: ready=%v retryAt=%v", ok, retryAt)
	}
	if err := os.Remove(filepath.Join(dir, ".credentials.json")); err != nil {
		t.Fatal(err)
	}
	if ok, _, _ := p.ready(now); ok {
		t.Fatal("no credential: ready")
	}
	// An environment token is always ready.
	co.Getenv = func(k string) string {
		if k == "CLAUDE_CODE_OAUTH_TOKEN" {
			return "env-tok"
		}
		return ""
	}
	if ok, _, _ := newCredPark(context.Background(), co, nil, time.Minute, nil).ready(now); !ok {
		t.Fatal("env token: not ready")
	}
}

func (p *credPark) started() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.refreshes
}

func waitRefreshIdle(t *testing.T, p *credPark) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		p.mu.Lock()
		busy := p.refreshing
		p.mu.Unlock()
		if !busy {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("background refresh never finished")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
