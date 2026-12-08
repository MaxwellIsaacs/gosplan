package reconcile

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// ArgvSHA256 is the lowercase hex sha256 of argv's elements joined by single
// NUL bytes (no trailing NUL): the launch event's argv_sha256.
func ArgvSHA256(argv []string) string {
	sum := sha256.Sum256([]byte(strings.Join(argv, "\x00")))
	return hex.EncodeToString(sum[:])
}
