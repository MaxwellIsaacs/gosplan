// Owned by task 3.b of OPERATION_VITTLES; stub until then.

package main

// cmdBudgetShow implements `nr budget [--json]` (spec §15.1).
func cmdBudgetShow(args []string) int {
	fs, c := newBudgetFlags("")
	if _, ok := parseBudgetArgs(fs, args); !ok {
		return exitError
	}
	s, _, code, done := openBudgetStore("nr budget", c)
	if done {
		return code
	}
	defer s.Close()
	return notImplemented("nr budget")
}
