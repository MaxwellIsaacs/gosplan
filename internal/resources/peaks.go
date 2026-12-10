// Package resources holds the record of how much memory a gate command
// needed (peaks.jsonl) and the helpers that read and write it. It depends on
// the standard library only.
package resources

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strconv"
)

// PeakSchema is the schema tag of one record.
const PeakSchema = "gosplan.peak/v1"

// PeaksFile is the name of the file a gate's log directory holds the records in.
const PeaksFile = "peaks.jsonl"

// Peak is one line of peaks.jsonl: the peak memory of one gate command.
type Peak struct {
	Schema     string `json:"schema"`
	TS         string `json:"ts"`
	Gate       string `json:"gate"`
	CmdSHA256  string `json:"cmd_sha256"`
	ExitCode   int    `json:"exit_code"`
	TimedOut   bool   `json:"timed_out"`
	DurationMS int64  `json:"duration_ms"`
	PeakBytes  int64  `json:"peak_bytes"`
	Source     string `json:"source"`
	LowerBound bool   `json:"lower_bound"`
}

// CmdSHA256 is the lowercase hex SHA-256 of a command's shell text.
func CmdSHA256(shell string) string {
	h := sha256.Sum256([]byte(shell))
	return hex.EncodeToString(h[:])
}

// AppendPeaks appends one line per record to path, creating the parent
// directory (0700) and the file (0600). Each line is one write.
func AppendPeaks(path string, recs ...Peak) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	for _, r := range recs {
		b, err := json.Marshal(r)
		if err != nil {
			f.Close()
			return err
		}
		if _, err := f.Write(append(b, '\n')); err != nil {
			f.Close()
			return err
		}
	}
	return f.Close()
}

// ReadPeaks returns the records of path in order. A missing file is no
// records; a line that does not parse or has another schema is skipped.
func ReadPeaks(path string) ([]Peak, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Peak
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			var p Peak
			if json.Unmarshal(line, &p) == nil && p.Schema == PeakSchema {
				out = append(out, p)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return out, nil
			}
			return out, err
		}
	}
}

// Quantile is the nearest-rank quantile: element ceil(q*n) (1-based) of the
// sorted values, clamped to [1, n]. It sorts a copy. false for no values.
func Quantile(values []int64, q float64) (int64, bool) {
	n := len(values)
	if n == 0 {
		return 0, false
	}
	s := append([]int64(nil), values...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	rank := int64(1)
	switch {
	case q != q || q <= 0:
	case q >= 1:
		rank = int64(n)
	default:
		r, ok := new(big.Rat).SetString(strconv.FormatFloat(q, 'g', -1, 64))
		if ok {
			r.Mul(r, new(big.Rat).SetInt64(int64(n)))
			// ceil of a non-negative rational
			quo := new(big.Int).Quo(r.Num(), r.Denom())
			if new(big.Int).Mul(quo, r.Denom()).Cmp(r.Num()) != 0 {
				quo.Add(quo, big.NewInt(1))
			}
			rank = quo.Int64()
		}
	}
	if rank < 1 {
		rank = 1
	}
	if rank > int64(n) {
		rank = int64(n)
	}
	return s[rank-1], true
}
