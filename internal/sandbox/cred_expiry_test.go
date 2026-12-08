package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestExpiringErrorKeepsTextAndAs(t *testing.T) {
	dir := t.TempDir()
	exp := time.Date(2026, 12, 5, 11, 56, 23, 0, time.UTC)
	now := exp.Add(-10 * time.Minute)
	b := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"tok","expiresAt":%d}}`, exp.UnixMilli())
	if err := os.WriteFile(filepath.Join(dir, credFileName), []byte(b), 0o600); err != nil {
		t.Fatal(err)
	}
	o := CredOptions{Mode: "token", Getenv: func(string) string { return "" }, ClaudeDir: dir, MinLife: 30 * time.Minute, Now: func() time.Time { return now }}
	_, err := ResolveCredential(context.Background(), o)
	want := `sandbox credential: access token expires at 2026-12-05T11:56:23Z; run "claude setup-token" and export CLAUDE_CODE_OAUTH_TOKEN`
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %s", err, want)
	}
	var ee *ExpiringError
	if !errors.As(fmt.Errorf("wrapped: %w", err), &ee) {
		t.Fatalf("errors.As(%T) failed", err)
	}
	if !ee.ExpiresAt.Equal(exp) || ee.MinLife != 30*time.Minute {
		t.Errorf("ExpiringError %+v", ee)
	}
	if got, err := FileExpiry(o); err != nil || !got.Equal(exp) {
		t.Errorf("FileExpiry = %v, %v", got, err)
	}
}

func TestRefreshFileSkipsWhenValid(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	write := func(exp time.Time) {
		b := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"tok","expiresAt":%d}}`, exp.UnixMilli())
		if err := os.WriteFile(filepath.Join(dir, credFileName), []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	o := CredOptions{Mode: "token", ClaudeDir: dir, MinLife: 30 * time.Minute, Now: func() time.Time { return now },
		Refresh: func(context.Context) error { calls++; return nil }}
	write(now.Add(2 * time.Hour))
	if err := RefreshFile(context.Background(), o); err != nil || calls != 0 {
		t.Fatalf("valid token: err %v, %d refreshes", err, calls)
	}
	write(now.Add(time.Minute))
	if err := RefreshFile(context.Background(), o); err != nil || calls != 1 {
		t.Fatalf("short token: err %v, %d refreshes", err, calls)
	}
}
