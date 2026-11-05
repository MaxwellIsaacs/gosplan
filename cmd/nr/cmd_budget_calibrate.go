// Owned by task 3.c of OPERATION_VITTLES; stub until then.

package main

// cmdBudgetCalibrate implements `nr budget calibrate [--since DUR]` (spec §15.3).
func cmdBudgetCalibrate(args []string) int {
	fs, c := newBudgetFlags("calibrate")
	_ = fs.Duration("since", 0, "only data newer than this (default: all)")
	if _, ok := parseBudgetArgs(fs, args); !ok {
		return exitError
	}
	s, _, code, done := openBudgetStore("nr budget calibrate", c)
	if done {
		return code
	}
	defer s.Close()
	return notImplemented("nr budget calibrate")
}
