# RED.md: expected failures of the red-by-design tests

PROTECTED (OPERATION_CONFORMANCE). Max reviews every change by hand. Each row
is a test that must FAIL today, and the regexp (Go RE2, matched against that
test's full `go test -v` output) is the assertion it must fail on. A test not
listed here is green and must pass. A later operation may move a row out of
this table (because the test went green) or change its text only through a
Max-reviewed commit; it may never edit the test itself.

| test | clause | expected failure |
|---|---|---|
| `TestRunSequenceE2E` | `OPERATION_DYNAMO/spec.md#DY-RUN-E2E, OPERATION_DYNAMO/spec.md#DY-RUN-EXIT` | `nr run: want exit 0, got exit=2` |
| `TestRunTierDerivedEdges` | `OPERATION_DYNAMO/spec.md#DY-SEQ-TIERS` | `nr run --dry-run: want exit 0, got exit=2` |
| `TestRunSpecValidation` | `OPERATION_DYNAMO/spec.md#DY-SEQ-VALIDATE` | `control: valid spec nr run --dry-run: want exit 0, got exit=2` |
| `TestRunExplicitDepsReplaceTiers` | `OPERATION_DYNAMO/spec.md#DY-DEPS-EXPLICIT` | `nr run: want exit 0, got exit=2` |
| `TestRunNoTierBarrier` | `OPERATION_DYNAMO/spec.md#DY-NO-BARRIER` | `nr run \(2\.b always fails\): want exit 1, got exit=2` |
| `TestRunAbandonsDescendants` | `OPERATION_DYNAMO/spec.md#DY-ABANDON, OPERATION_DYNAMO/spec.md#DY-RUN-EXIT` | `nr run \(2\.a fails\): want exit 1, got exit=2` |
| `TestRunDependencyOrder` | `OPERATION_DYNAMO/spec.md#DY-DEP-ORDER` | `nr run: want exit 0, got exit=2` |
| `TestRunNeverTwiceAtOnce` | `OPERATION_DYNAMO/spec.md#DY-READY-ONCE` | `nr run: want exit 0, got exit=2` |
| `TestRunMaxParallel` | `OPERATION_DYNAMO/spec.md#DY-CAPACITY` | `nr run --max-parallel 2: want exit 0, got exit=2` |
| `TestRunUsesWorkqueue` | `OPERATION_DYNAMO/spec.md#DY-WORKQUEUE` | `nr does not link k8s\.io/client-go/util/workqueue` |
| `TestRunRetryModelAndSession` | `OPERATION_DYNAMO/spec.md#DY-RETRY-MODEL` | `nr run: want exit 0, got exit=2` |
| `TestRunWorkerArgv` | `OPERATION_DYNAMO/spec.md#DY-ARGV` | `nr run --max-turns 7: want exit 0, got exit=2` |
| `TestRunWorkerEnv` | `OPERATION_DYNAMO/spec.md#DY-ENV` | `nr run: want exit 0, got exit=2` |
| `TestRunVerdictOnlyFromVerifier` | `OPERATION_DYNAMO/spec.md#DY-VERDICT-SOURCE` | `nr run \(worker claims pass, tree fails\): want exit 1, got exit=2` |
| `TestRunNRBlocked` | `OPERATION_DYNAMO/spec.md#DY-NR-BLOCKED` | `nr run \(1\.a blocked\): want exit 1, got exit=2` |
| `TestRunIntegrationBranch` | `OPERATION_DYNAMO/spec.md#DY-INTEGRATION` | `nr run: want exit 0, got exit=2` |
| `TestRunEventsOutbox` | `OPERATION_DYNAMO/spec.md#DY-OUTBOX` | `nr run: want exit 0, got exit=2` |
| `TestRunLeaseReclaimAfterCrash` | `OPERATION_DYNAMO/spec.md#DY-LEASE-RECLAIM` | `nr run exited \(code 2\) before worker 1\.a attempt 1 recorded "child"` |
| `TestRunStallKillsGroupAndRetries` | `OPERATION_DYNAMO/spec.md#DY-STALL` | `nr run --stall-timeout 2s: want exit 0, got exit=2` |
| `TestRunRetryBackoff` | `OPERATION_DYNAMO/spec.md#DY-BACKOFF` | `nr run \(two stalls, then pass\): want exit 0, got exit=2` |
| `TestRunMaxAttemptsThenFailed` | `OPERATION_DYNAMO/spec.md#DY-BACKOFF` | `nr run \(worker always exits 3\): want exit 1, got exit=2` |
| `TestRunResumeSkipsPassed` | `OPERATION_DYNAMO/spec.md#DY-RESUME` | `nr run exited \(code 2\) before worker 2\.a attempt 1 recorded "child"` |
| `TestStoreWALAndSchema` | `OPERATION_DYNAMO/spec.md#DY-SQLITE-WAL` | `nr run: want exit 0, got exit=2` |
| `TestStoreBeginImmediateBusy` | `OPERATION_DYNAMO/spec.md#DY-SQLITE-IMMEDIATE` | `nr run \(first run\): want exit 0, got exit=2` |
| `TestAttestEnvelopeShape` | `OPERATION_DYNAMO/spec.md#DY-KEYGEN, OPERATION_DYNAMO/spec.md#DY-ATTEST-DSSE` | `nr keygen: want exit 0, got exit=2` |
| `TestAttestFailVerdictLevels` | `OPERATION_DYNAMO/spec.md#DY-ATTEST-DSSE` | `nr keygen: want exit 0, got exit=2` |
| `TestAttestVerifyAcceptsValid` | `OPERATION_DYNAMO/spec.md#DY-ATTEST-VERIFY` | `nr keygen: want exit 0, got exit=2` |
| `TestAttestMeaningLine` | `OPERATION_DYNAMO/spec.md#DY-ATTEST-MEANING` | `nr keygen: want exit 0, got exit=2` |
| `TestAttestTamperedPayloadRejected` | `OPERATION_DYNAMO/spec.md#DY-ATTEST-VERIFY` | `nr keygen: want exit 0, got exit=2` |
| `TestAttestWrongKeyRejected` | `OPERATION_DYNAMO/spec.md#DY-ATTEST-VERIFY` | `nr keygen: want exit 0, got exit=2` |
| `TestAttestTreeMismatchRejected` | `OPERATION_DYNAMO/spec.md#DY-ATTEST-VERIFY` | `nr keygen: want exit 0, got exit=2` |
| `TestKeygenRefusesGitWorkTree` | `OPERATION_DYNAMO/spec.md#DY-KEYGEN` | `nr keygen: want exit 0, got exit=2` |
| `TestRunSignsVerdicts` | `OPERATION_DYNAMO/spec.md#DY-ATTEST-RUN` | `nr keygen: want exit 0, got exit=2` |
| `TestMutationAdvisoryNeverDecides` | `OPERATION_DYNAMO/spec.md#DY-MUTATION-ADVISORY` | `nr run --mutation advisory: want exit 0, got exit=2` |
| `TestMutationArgvNoThresholdFlags` | `OPERATION_DYNAMO/spec.md#DY-MUTATION-ARGV` | `nr run --mutation advisory: want exit 0, got exit=2` |
| `TestMutationUnavailableBinary` | `OPERATION_DYNAMO/spec.md#DY-MUTATION-ARGV, OPERATION_DYNAMO/spec.md#DY-MUTATION-ADVISORY` | `nr run --gremlins <missing>: want exit 0, got exit=2` |
| `TestWindowsFromRateLimitEvent` | `OPERATION_DYNAMO/spec.md#DY-WINDOW-STREAM` | `nr run \(worker emits rate_limit_event\): want exit 0, got exit=2` |
| `TestWindowsFallbackFields` | `OPERATION_DYNAMO/spec.md#DY-WINDOW-FALLBACK` | `nr run \(worker emits partial/junk lines\): want exit 0, got exit=2` |
| `TestWindowsUsageProbe` | `OPERATION_DYNAMO/spec.md#DY-WINDOW-USAGE` | `nr run --usage-probe=true: want exit 0, got exit=2` |
| `TestWindowsUsageParseFailed` | `OPERATION_DYNAMO/spec.md#DY-WINDOW-USAGE` | `nr run --usage-probe=true: want exit 0, got exit=2` |
| `TestWindowsProbeOff` | `OPERATION_DYNAMO/spec.md#DY-WINDOW-USAGE` | `nr run --usage-probe=false: want exit 0, got exit=2` |
| `TestStatusJSONSchema` | `OPERATION_DYNAMO/spec.md#DY-STATUS-SCHEMA` | `nr run: want exit 0, got exit=2` |
| `TestStatusText` | `OPERATION_DYNAMO/spec.md#DY-STATUS-TEXT` | `nr run: want exit 0, got exit=2` |
| `TestCoreContract` | `OPERATION_DYNAMO/spec.md#CORE-CONTRACT` | `internal/core contract probe does not build` |
| `TestCoreRetryDelay` | `OPERATION_DYNAMO/spec.md#CORE-RETRYDELAY, OPERATION_DYNAMO/spec.md#DY-BACKOFF` | `internal/core contract probe does not build` |
