package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Credential is the one credential variable of a launch. Value is a
// secret: it never appears in an argv, a log line or an error.
type Credential struct{ Name, Value, Source string }

// CredOptions configures credential resolution.
type CredOptions struct {
	Mode      string // "token" | "none"
	Getenv    func(string) string
	ClaudeDir string // $CLAUDE_CONFIG_DIR, else ~/.claude
	MinLife   time.Duration
	Now       func() time.Time
	Refresh   func(ctx context.Context) error // runs the prober once; nil = no refresher
}

const (
	envOAuthToken = "CLAUDE_CODE_OAUTH_TOKEN"
	envAPIKey     = "ANTHROPIC_API_KEY"
	credFileName  = ".credentials.json"
)

// refreshMu makes refreshes single-flight across all launches: a rotating
// refresh token raced twice can log the operator out (spec §6.3).
var refreshMu sync.Mutex

// credFile decodes only the two fields the sandbox may read; the refresh
// token and mcpOAuth are ignored by the decoder.
type credFile struct {
	ClaudeAiOauth struct {
		AccessToken string `json:"accessToken"`
		ExpiresAt   int64  `json:"expiresAt"` // Unix milliseconds
	} `json:"claudeAiOauth"`
}

var errNoFile = errors.New("no credentials file")

func (o CredOptions) getenv(k string) string {
	if o.Getenv != nil {
		return o.Getenv(k)
	}
	return os.Getenv(k)
}

func (o CredOptions) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

func (o CredOptions) path() string { return filepath.Join(o.ClaudeDir, credFileName) }

// readCredFile reads the file fresh. errNoFile means absent or without an
// access token; any other error is unparseable. Errors carry no content.
func (o CredOptions) readCredFile() (token string, expires time.Time, err error) {
	b, err := os.ReadFile(o.path())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", time.Time{}, errNoFile
		}
		return "", time.Time{}, fmt.Errorf("sandbox credential: read %s: %w", o.path(), errors.Unwrap(err))
	}
	var f credFile
	if json.Unmarshal(b, &f) != nil {
		return "", time.Time{}, fmt.Errorf("sandbox credential: %s is not valid credentials JSON", o.path())
	}
	if f.ClaudeAiOauth.AccessToken == "" {
		return "", time.Time{}, errNoFile
	}
	return f.ClaudeAiOauth.AccessToken, time.UnixMilli(f.ClaudeAiOauth.ExpiresAt), nil
}

func (o CredOptions) fromEnv() (Credential, bool) {
	for _, n := range []string{envOAuthToken, envAPIKey} {
		if v := o.getenv(n); v != "" {
			return Credential{Name: n, Value: v, Source: "env:" + n}, true
		}
	}
	return Credential{}, false
}

// ExpiringError is a credentials-file token with less life left than the
// launch needs (MinLife). Callers tell it apart with errors.As: it is the
// operator's token running out, nothing a task did.
type ExpiringError struct {
	ExpiresAt time.Time
	MinLife   time.Duration
}

func (e *ExpiringError) Error() string {
	return fmt.Sprintf("sandbox credential: access token expires at %s; run \"claude setup-token\" and export CLAUDE_CODE_OAUTH_TOKEN",
		e.ExpiresAt.UTC().Format(time.RFC3339))
}

func expiryErr(exp time.Time, minLife time.Duration) error {
	return &ExpiringError{ExpiresAt: exp, MinLife: minLife}
}

var errNoCred = errors.New("sandbox credential: none found (set CLAUDE_CODE_OAUTH_TOKEN, ANTHROPIC_API_KEY, or log in with claude)")

// fileCred returns the file credential if its expiry is at least need after
// now, running the single-flight refresher once when it is not.
func (o CredOptions) fileCred(ctx context.Context, need time.Duration) (Credential, error) {
	ok := func(exp time.Time) bool { return !exp.Before(o.now().Add(need)) }
	tok, exp, err := o.readCredFile()
	if err != nil {
		if errors.Is(err, errNoFile) {
			return Credential{}, errNoCred
		}
		return Credential{}, err
	}
	if !ok(exp) && o.Refresh != nil {
		refreshMu.Lock()
		tok, exp, err = o.readCredFile() // a launch that waited re-reads first
		if err == nil && !ok(exp) {
			if rerr := o.Refresh(ctx); rerr != nil {
				refreshMu.Unlock()
				return Credential{}, fmt.Errorf("sandbox credential: refresh failed: %w", rerr)
			}
			tok, exp, err = o.readCredFile()
		}
		refreshMu.Unlock()
		if err != nil {
			if errors.Is(err, errNoFile) {
				return Credential{}, errNoCred
			}
			return Credential{}, err
		}
	}
	if !ok(exp) {
		return Credential{}, expiryErr(exp, need)
	}
	return Credential{Name: envOAuthToken, Value: tok, Source: "file:" + o.path()}, nil
}

// ResolveCredential picks the credential for one launch.
func ResolveCredential(ctx context.Context, o CredOptions) (Credential, error) {
	switch o.Mode {
	case "none":
		return Credential{}, nil
	case "token":
	default:
		return Credential{}, fmt.Errorf("sandbox credential: unknown mode %q", o.Mode)
	}
	if c, ok := o.fromEnv(); ok {
		return c, nil
	}
	return o.fileCred(ctx, o.MinLife)
}

// CheckCredential reports which source a launch would use (probe step 4).
func CheckCredential(o CredOptions) (source string, err error) {
	switch o.Mode {
	case "none":
		return "", nil
	case "token":
	default:
		return "", fmt.Errorf("sandbox credential: unknown mode %q", o.Mode)
	}
	if c, ok := o.fromEnv(); ok {
		return c.Source, nil
	}
	c, err := o.fileCred(context.Background(), 0)
	if err != nil {
		return "", err
	}
	return c.Source, nil
}

// FileExpiry reads the credentials file fresh and returns its access
// token's expiry (no content). An absent file or token is an error.
func FileExpiry(o CredOptions) (time.Time, error) {
	_, exp, err := o.readCredFile()
	if errors.Is(err, errNoFile) {
		return time.Time{}, errNoCred
	}
	return exp, err
}

// RefreshFile runs o.Refresh once under the same single-flight lock the
// launches use, unless the file already holds a token valid for o.MinLife
// (a refresh that waited re-reads first). nil Refresh does nothing.
func RefreshFile(ctx context.Context, o CredOptions) error {
	if o.Refresh == nil {
		return nil
	}
	refreshMu.Lock()
	defer refreshMu.Unlock()
	if _, exp, err := o.readCredFile(); err == nil && !exp.Before(o.now().Add(o.MinLife)) {
		return nil
	}
	if err := o.Refresh(ctx); err != nil {
		return fmt.Errorf("sandbox credential: refresh failed: %w", err)
	}
	return nil
}
