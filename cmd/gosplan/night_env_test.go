package main

import "os"

// The tests of this package drive `gosplan run` in-process and expect a run
// with only blocked work left to end at once. --answer-wait defaults to 12
// hours (OPERATION_STAMINA), so the package sets its environment default to
// "do not wait"; a test of the wait itself passes --answer-wait, which wins.
func init() {
	if os.Getenv(answerWaitEnv) == "" {
		os.Setenv(answerWaitEnv, "0")
	}
}
