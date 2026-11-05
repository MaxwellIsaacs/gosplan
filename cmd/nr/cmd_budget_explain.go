// Owned by task 3.b of OPERATION_VITTLES; stub until then.

package main

import (
	"fmt"
	"os"
)

// cmdBudgetExplain implements `nr budget explain TASK [--run ID]` (spec §15.2).
func cmdBudgetExplain(args []string) int {
	fs, c := newBudgetFlags("explain")
	_ = fs.String("run", "", "run id (default: newest run)")
	pos, ok := parseBudgetArgs(fs, args)
	if !ok {
		return exitError
	}
	if len(pos) != 1 {
		fmt.Fprintln(os.Stderr, "nr budget explain: exactly one TASK is required")
		return exitError
	}
	s, _, code, done := openBudgetStore("nr budget explain", c)
	if done {
		return code
	}
	defer s.Close()
	return notImplemented("nr budget explain")
}
