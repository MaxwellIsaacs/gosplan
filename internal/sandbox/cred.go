package sandbox

import (
	"context"
	"errors"
	"time"
)

// Stubs laid down by OPERATION_IRONCLAD task 1.a; task 2.d owns this file
// and replaces the bodies (spec §6.3, §6.4).

var errCredNotBuilt = errors.New("sandbox: credential not built")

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

// ResolveCredential picks the credential for one launch.
func ResolveCredential(ctx context.Context, o CredOptions) (Credential, error) {
	return Credential{}, errCredNotBuilt
}

// CheckCredential reports which source a launch would use (probe step 4).
func CheckCredential(o CredOptions) (source string, err error) {
	return "", errCredNotBuilt
}
