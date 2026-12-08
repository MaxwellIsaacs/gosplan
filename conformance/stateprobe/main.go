//go:build nrstate

// PROTECTED (OPERATION_CONFORMANCE). Max reviews every change to this file
// by hand. Later operations must not edit it to make a test pass.
//
// Command stateprobe opens a fresh gosplan state database with the store's
// own Open (internal/state) and prints, as JSON, what its writer connection
// reports for `PRAGMA synchronous` and `PRAGMA journal_mode`, for
// conformance/touchstone_test.go (OPERATION_TOUCHSTONE TC-STATE-SYNC).
// `synchronous` is a per-connection setting that SQLite does not store in
// the file, so the sqlite3 CLI cannot see it; this probe asks the very
// connection gosplan writes through. It uses only state.Open and
// (*state.Store).DB(), which exist before and after TOUCHSTONE. It is built
// only with -tags nrstate, like coreprobe.
//
//	go run -tags nrstate ./conformance/stateprobe <path/to/gosplan.db>
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/MaxwellIsaacs/gosplan/internal/state"
)

func main() {
	out := map[string]any{}
	defer func() {
		b, _ := json.Marshal(out)
		fmt.Println(string(b))
	}()
	if len(os.Args) != 2 {
		out["open_error"] = "usage: stateprobe <db path>"
		return
	}
	s, err := state.Open(os.Args[1])
	if err != nil {
		out["open_error"] = err.Error()
		return
	}
	defer s.Close()
	var sync int
	if err := s.DB().QueryRow("PRAGMA synchronous").Scan(&sync); err != nil {
		out["query_error"] = err.Error()
		return
	}
	var mode string
	if err := s.DB().QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		out["query_error"] = err.Error()
		return
	}
	out["synchronous"] = sync
	out["journal_mode"] = mode
}
