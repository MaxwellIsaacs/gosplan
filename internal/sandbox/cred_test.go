package sandbox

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
)

var credNow = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

const (
	credAccess  = "access-SECRET-aaa"
	credRefresh = "refresh-SECRET-bbb"
	credMCP     = "mcp-SECRET-ccc"
)

func credWrite(t *testing.T, dir string, exp time.Time) {
	t.Helper()
	body := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":%q,"refreshToken":%q,"expiresAt":%d,"scopes":["x"]},"mcpOAuth":{"srv":{"accessToken":%q}}}`,
		credAccess, credRefresh, exp.UnixMilli(), credMCP)
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func credOpts(dir string, env map[string]string) CredOptions {
	return CredOptions{
		Mode:      "token",
		Getenv:    func(k string) string { return env[k] },
		ClaudeDir: dir,
		MinLife:   30 * time.Minute,
		Now:       func() time.Time { return credNow },
	}
}

func credNoSecrets(t *testing.T, c Credential, err error) {
	t.Helper()
	s := fmt.Sprintf("%+v", c)
	if err != nil {
		s += err.Error()
	}
	if c.Value != credAccess {
		s = fmt.Sprintf("%+v", c) + s
	}
	for _, bad := range []string{credRefresh, credMCP} {
		if strings.Contains(s, bad) {
			t.Fatalf("secret %q leaked in %s", bad, s)
		}
	}
	if err != nil && strings.Contains(err.Error(), credAccess) {
		t.Fatalf("access token leaked in error: %v", err)
	}
}

func TestCredSourceOrder(t *testing.T) {
	dir := t.TempDir()
	credWrite(t, dir, credNow.Add(time.Hour))
	ctx := context.Background()
	cases := []struct {
		name string
		env  map[string]string
		want Credential
	}{
		{"oauth env", map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "t1"}, Credential{"CLAUDE_CODE_OAUTH_TOKEN", "t1", "env:CLAUDE_CODE_OAUTH_TOKEN"}},
		{"api key env", map[string]string{"ANTHROPIC_API_KEY": "k1"}, Credential{"ANTHROPIC_API_KEY", "k1", "env:ANTHROPIC_API_KEY"}},
		{"env beats file, oauth beats key", map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "t1", "ANTHROPIC_API_KEY": "k1"}, Credential{"CLAUDE_CODE_OAUTH_TOKEN", "t1", "env:CLAUDE_CODE_OAUTH_TOKEN"}},
		{"empty oauth falls through to key", map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "", "ANTHROPIC_API_KEY": "k1"}, Credential{"ANTHROPIC_API_KEY", "k1", "env:ANTHROPIC_API_KEY"}},
		{"empty env falls to file", map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "", "ANTHROPIC_API_KEY": ""}, Credential{"CLAUDE_CODE_OAUTH_TOKEN", credAccess, "file:" + filepath.Join(dir, ".credentials.json")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ResolveCredential(ctx, credOpts(dir, c.env))
			if err != nil || got != c.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, c.want)
			}
			src, err := CheckCredential(credOpts(dir, c.env))
			if err != nil || src != c.want.Source {
				t.Fatalf("check: %q, %v; want %q", src, err, c.want.Source)
			}
			credNoSecrets(t, got, nil)
		})
	}
}

func TestCredFileExpired(t *testing.T) {
	dir := t.TempDir()
	credWrite(t, dir, credNow.Add(-time.Hour))
	o := credOpts(dir, nil)
	c, err := ResolveCredential(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), `access token expires at 2026-11-21T11:00:00Z; run "claude setup-token" and export CLAUDE_CODE_OAUTH_TOKEN`) {
		t.Fatalf("got %+v, %v", c, err)
	}
	credNoSecrets(t, c, err)
	if c.Value != "" {
		t.Fatal("value returned with error")
	}
	if _, err := CheckCredential(o); err == nil {
		t.Fatal("check accepted expired file")
	}
}

func TestCredWithinMinLifeNoRefresher(t *testing.T) {
	dir := t.TempDir()
	credWrite(t, dir, credNow.Add(10*time.Minute))
	o := credOpts(dir, nil)
	if _, err := ResolveCredential(context.Background(), o); err == nil || !strings.Contains(err.Error(), "expires at") {
		t.Fatalf("err = %v", err)
	}
	// Check has no min-life requirement.
	if src, err := CheckCredential(o); err != nil || !strings.HasPrefix(src, "file:") {
		t.Fatalf("check: %q %v", src, err)
	}
}

func TestCredRefreshOnce(t *testing.T) {
	dir := t.TempDir()
	credWrite(t, dir, credNow.Add(10*time.Minute))
	var calls int
	o := credOpts(dir, nil)
	o.Refresh = func(context.Context) error { calls++; credWrite(t, dir, credNow.Add(8*time.Hour)); return nil }
	c, err := ResolveCredential(context.Background(), o)
	if err != nil || c.Value != credAccess || calls != 1 {
		t.Fatalf("got %+v, %v, calls %d", c, err, calls)
	}
	credNoSecrets(t, c, err)
}

func TestCredRefreshChangesNothing(t *testing.T) {
	dir := t.TempDir()
	credWrite(t, dir, credNow.Add(10*time.Minute))
	var calls int
	o := credOpts(dir, nil)
	o.Refresh = func(context.Context) error { calls++; return nil }
	c, err := ResolveCredential(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "expires at") || calls != 1 {
		t.Fatalf("got %+v, %v, calls %d", c, err, calls)
	}
	credNoSecrets(t, c, err)
}

func TestCredCheckRefreshes(t *testing.T) {
	dir := t.TempDir()
	credWrite(t, dir, credNow.Add(-time.Minute))
	var calls int
	o := credOpts(dir, nil)
	o.Refresh = func(context.Context) error { calls++; credWrite(t, dir, credNow.Add(time.Hour)); return nil }
	src, err := CheckCredential(o)
	if err != nil || calls != 1 || src != "file:"+filepath.Join(dir, ".credentials.json") {
		t.Fatalf("%q %v %d", src, err, calls)
	}
}

func TestCredRefreshSingleFlight(t *testing.T) {
	dir := t.TempDir()
	credWrite(t, dir, credNow.Add(10*time.Minute))
	var calls atomic.Int32
	o := credOpts(dir, nil)
	o.Refresh = func(context.Context) error {
		calls.Add(1)
		time.Sleep(50 * time.Millisecond) // policy: widen the race window
		credWrite(t, dir, credNow.Add(8*time.Hour))
		return nil
	}
	var wg sync.WaitGroup
	errs := make([]error, 3)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = ResolveCredential(context.Background(), o)
		}()
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("refresher ran %d times, want 1", n)
	}
}

func TestCredFileProblems(t *testing.T) {
	o := credOpts(t.TempDir(), nil)
	if _, err := ResolveCredential(context.Background(), o); err == nil || !strings.Contains(err.Error(), "none found") {
		t.Fatalf("missing file: %v", err)
	}
	if _, err := CheckCredential(o); err == nil || !strings.Contains(err.Error(), "none found") {
		t.Fatalf("check missing: %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(`{"claudeAiOauth": {"accessToken": "`+credAccess+credRefresh), 0o600); err != nil {
		t.Fatal(err)
	}
	o = credOpts(dir, nil)
	_, err := ResolveCredential(context.Background(), o)
	if err == nil || strings.Contains(err.Error(), credAccess) || strings.Contains(err.Error(), credRefresh) {
		t.Fatalf("malformed: %v", err)
	}
	if _, err := CheckCredential(o); err == nil {
		t.Fatal("check accepted malformed file")
	}
}

func TestCredModes(t *testing.T) {
	o := credOpts(t.TempDir(), map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "t"})
	o.Mode = "none"
	if c, err := ResolveCredential(context.Background(), o); err != nil || c != (Credential{}) {
		t.Fatalf("none: %+v %v", c, err)
	}
	o.Mode = "bogus"
	if _, err := ResolveCredential(context.Background(), o); err == nil {
		t.Fatal("unknown mode accepted")
	}
	if _, err := CheckCredential(o); err == nil {
		t.Fatal("check: unknown mode accepted")
	}
}

func TestCredNeverWritesFile(t *testing.T) {
	dir := t.TempDir()
	credWrite(t, dir, credNow.Add(time.Hour))
	p := filepath.Join(dir, ".credentials.json")
	before, _ := os.Stat(p)
	if _, err := ResolveCredential(context.Background(), credOpts(dir, nil)); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(p)
	if !before.ModTime().Equal(after.ModTime()) || before.Mode() != after.Mode() {
		t.Fatal("credentials file touched")
	}
}
