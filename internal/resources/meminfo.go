package resources

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// MeminfoPath is the file MemAvailable is read from.
const MeminfoPath = "/proc/meminfo"

// GateKey names one gate command of the project: the gate as a verdict
// names it ("cmd:test") and the SHA-256 of its shell text (CmdSHA256, the
// hash internal/verify/exec.go puts in each Peak record; the two must agree).
type GateKey struct {
	Gate      string
	CmdSHA256 string
}

// MemAvailable reads the MemAvailable line of path (normally MeminfoPath),
// "MemAvailable:   <n> kB", and returns it in bytes. It reads the file on
// every call. A file with no such line, or a value that is not a number, is
// an error.
func MemAvailable(path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		rest, ok := strings.CutPrefix(sc.Text(), "MemAvailable:")
		if !ok {
			continue
		}
		fs := strings.Fields(rest)
		if len(fs) == 0 {
			return 0, fmt.Errorf("%s: MemAvailable line has no value", path)
		}
		n, err := strconv.ParseInt(fs[0], 10, 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("%s: MemAvailable value %q is not a number", path, fs[0])
		}
		if len(fs) > 1 && !strings.EqualFold(fs[1], "kB") {
			return 0, fmt.Errorf("%s: MemAvailable unit %q, want kB", path, fs[1])
		}
		return n * 1024, nil
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}
	return 0, errors.New(path + ": no MemAvailable line")
}

// NeedFor is the need of one gate: the q-quantile (nearest rank) of the
// PeakBytes of the records that match key by gate and cmd_sha256. false when
// no record matches.
func NeedFor(recs []Peak, key GateKey, q float64) (int64, bool) {
	var vals []int64
	for _, p := range recs {
		if p.Gate == key.Gate && p.CmdSHA256 == key.CmdSHA256 {
			vals = append(vals, p.PeakBytes)
		}
	}
	return Quantile(vals, q)
}
