# RED.md: expected failures of the red-by-design tests

PROTECTED (OPERATION_CONFORMANCE). Max reviews every change by hand. Each row
is a test that must FAIL today, and the regexp (Go RE2, matched against that
test's full `go test -v` output) is the assertion it must fail on. A test not
listed here is green and must pass. A later operation may move a row out of
this table (because the test went green) or change its text only through a
Max-reviewed commit; it may never edit the test itself.

The 45 OPERATION_DYNAMO rows were cleared at a5d0e0a (merge of
fix/dynamo-review): every one went green, `run.sh` reported "newly green 45,
unexpected 0", and master ef27864 has no row. The rows below are
OPERATION_VITTLES (budget) and the amended `TestStoreWALAndSchema`.

Most rows match the missing-flag failure (`want exit 0, got exit=2`): that is
how each test fails on master. Once task 1.a or 3.a adds the flags, those
tests fail on their behavioural assertion instead and `run.sh` reports them
WRONG RED. That is expected until task 4.a: the operation's tasks accept on
`grep -c '^GREEN FAILED'` = 0, not on `run.sh`'s exit code, and 4.a must turn
every row NEWLY GREEN.

| test | clause | expected failure |
|---|---|---|
| `TestStoreWALAndSchema` | `OPERATION_DYNAMO/spec.md#DY-SQLITE-WAL, OPERATION_VITTLES/spec.md#BG-SCHEMA` | `user_version: want 2, got "1"` |
| `TestBudgetObserveByDefault` | `OPERATION_VITTLES/spec.md#BG-MODE, OPERATION_VITTLES/spec.md#BG-EVENTS` | `nr run: no observe-mode notice on stderr` |
| `TestBudgetBootstrapOneAtATime` | `OPERATION_VITTLES/spec.md#BG-BOOTSTRAP` | `nr run --budget-config \(enforce, no observations\): want exit 0, got exit=2` |
| `TestBudgetParksUntilReset` | `OPERATION_VITTLES/spec.md#BG-ADMIT, OPERATION_VITTLES/spec.md#BG-PARK, OPERATION_VITTLES/spec.md#BG-POOLS` | `nr run --budget-config \(five_hour at 99%\): want exit 0, got exit=2` |
| `TestBudgetSettlesActualTokens` | `OPERATION_VITTLES/spec.md#BG-SETTLE` | `nr run --budget-config: want exit 0, got exit=2` |
| `TestBudgetEventsComplete` | `OPERATION_VITTLES/spec.md#BG-EVENTS` | `nr run --budget-config: want exit 0, got exit=2` |
| `TestBudgetClassHold` | `OPERATION_VITTLES/spec.md#BG-CLASS` | `nr run --budget-config \(classes\): want exit 0, got exit=2` |
| `TestBudgetSharedAcrossRuns` | `OPERATION_VITTLES/spec.md#BG-SHARED, OPERATION_VITTLES/spec.md#BG-ADMIT` | `run A exited or never started both workers \(starts: 0\)` |
| `TestBudgetRoutingOptIn` | `OPERATION_VITTLES/spec.md#BG-ROUTING, OPERATION_VITTLES/spec.md#BG-POOLS` | `nr run --budget-config \(routing on\): want exit 0, got exit=2` |
| `TestBudgetStaleTriggersProbe` | `OPERATION_VITTLES/spec.md#BG-STALE` | `nr run --budget-config --usage-probe=true: want exit 0, got exit=2` |
| `TestBudgetRateLimitedHoldsNewStarts` | `OPERATION_VITTLES/spec.md#BG-RATELIMITED` | `nr run --budget-config \(rejected window\): want exit 0, got exit=2` |
| `TestBudgetAPIRetryIsHeartbeat` | `OPERATION_VITTLES/spec.md#BG-HEARTBEAT` | `1\.a: an api_retry wait was killed as a stall: want 1 attempt, got 2` |
| `TestBudgetSameFailureBlocks` | `OPERATION_VITTLES/spec.md#BG-SAMEFAILURE` | `nr run --budget-config --max-attempts 5 \(no commits\): want exit 1, got exit=2` |
| `TestBudgetRetryStormCooldown` | `OPERATION_VITTLES/spec.md#BG-RETRYSTORM` | `nr run --budget-config --max-attempts 4 \(retry storm\): want exit 0, got exit=2` |
| `TestBudgetVerifierErrorHalts` | `OPERATION_VITTLES/spec.md#BG-VERIFIERERR` | `nr run --max-verify-errors 2 \(verifier always exits 2\): want exit 1, got exit=2` |
| `TestBudgetEstimateFromHistory` | `OPERATION_VITTLES/spec.md#BG-EST` | `nr budget --json: want exit 0, got exit=2` |
| `TestBudgetBeltMaxBudgetUSD` | `OPERATION_VITTLES/spec.md#BG-BELT, OPERATION_VITTLES/spec.md#BG-CLAIMS` | `nr run \(enforce, history\): want exit 0, got exit=2` |
| `TestBudgetCapUSDDrains` | `OPERATION_VITTLES/spec.md#BG-CAPS` | `nr run --cap-usd-estimate 0\.0015: want exit 1, got exit=2` |
| `TestBudgetDeadlineStops` | `OPERATION_VITTLES/spec.md#BG-DEADLINE` | `nr run --deadline \+6s: want exit 1, got exit=2` |
| `TestBudgetMigratesV1DB` | `OPERATION_VITTLES/spec.md#BG-SCHEMA` | `after nr run on a v1 nr\.db: user_version want 2, got "1"` |
| `TestBudgetShowAndReport` | `OPERATION_VITTLES/spec.md#BG-SURFACE, OPERATION_VITTLES/spec.md#BG-REPORT, OPERATION_VITTLES/spec.md#BG-CLAIMS` | `nr run --budget-config: want exit 0, got exit=2` |
| `TestBudgetExplainParked` | `OPERATION_VITTLES/spec.md#BG-EXPLAIN` | `nr run exited or never parked 2\.a` |
| `TestBudgetCalibrateShape` | `OPERATION_VITTLES/spec.md#BG-CALIBRATE` | `nr run --budget-config: want exit 0, got exit=2` |
| `TestBudgetReplayDetectsDrift` | `OPERATION_VITTLES/spec.md#BG-REPLAY` | `nr run --budget-config: want exit 0, got exit=2` |
