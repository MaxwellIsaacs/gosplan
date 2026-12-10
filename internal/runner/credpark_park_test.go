package runner

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/sandbox"
)

// The refresh-failure line used to say the run does not end by itself; with
// --max-park it does, and the line says so.
func TestCredParkRefreshFailureLineSaysTheRunEnds(t *testing.T) {
	dir := t.TempDir()
	t0 := time.Now()
	writeCredFile(t, dir, "tok-secret-1", t0.Add(10*time.Minute))
	refresh := func(ctx context.Context) error { return errors.New("refresh refused: revoked") }
	var errBuf lockedBuf
	co := sandbox.CredOptions{Mode: "token", Getenv: func(string) string { return "" }, ClaudeDir: dir, MinLife: 30 * time.Minute}
	p := newCredPark(context.Background(), co, refresh, time.Minute, &errBuf)
	if ok, _, _ := p.ready(t0); ok {
		t.Fatal("short token: ready")
	}
	waitRefreshIdle(t, p)
	out := errBuf.String()
	if !strings.Contains(out, "still waiting") {
		t.Fatalf("no refresh-failure line:\n%s", out)
	}
	if strings.Contains(out, "does not end by itself") {
		t.Errorf("the line still says the run does not end by itself:\n%s", out)
	}
	if !strings.Contains(out, "--max-park") {
		t.Errorf("the line does not name --max-park:\n%s", out)
	}
}
