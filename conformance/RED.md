# RED.md: expected failures of the red-by-design tests

PROTECTED (OPERATION_CONFORMANCE). Max reviews every change by hand. Each row
is a test that must FAIL today, and the regexp (Go RE2, matched against that
test's full `go test -v` output) is the assertion it must fail on. A test not
listed here is green and must pass. A later operation may move a row out of
this table (because the test went green) or change its text only through a
Max-reviewed commit; it may never edit the test itself.

The 45 OPERATION_DYNAMO rows were cleared at a5d0e0a (merge of
fix/dynamo-review). The 24 OPERATION_VITTLES rows (budget, and the amended
`TestStoreWALAndSchema`) were cleared at e67a773 (merge of vittles/final with
the Admit label fix): every one went green, `run.sh` reported "newly green
24, unexpected 0". The 9 OPERATION_BODYGUARD rows (worker sandbox, D7a) and
the 19 OPERATION_IRONCLAD rows (the complete sandbox: D7a + D7b + D7c) were
cleared when the IRONCLAD integration branch (7d6341a) was merged into main
in the 2026-12 consolidation: every one went green, `run.sh` reported
"green 113/113 ok, newly green 28, unexpected 0" on the merged tree.

The 22 OPERATION_TOUCHSTONE rows (the integrity core, Gosplan phase 1) were
added on 2026-12-07 with `conformance/touchstone_test.go`, staged on branch
`touchstone/base` for Max's review.

| test | clause | expected failure |
|---|---|---|
| `TestTouchstoneStateSynchronousFull` | `OPERATION_TOUCHSTONE/spec.md#TC-STATE-SYNC` | `TC-STATE-SYNC not met: PRAGMA synchronous = 1 on the store's writer connection, want 2 \(FULL\)` |
| `TestTouchstoneAttestRequiresPassed` | `OPERATION_TOUCHSTONE/spec.md#TC-ATTEST-RESULT` | `TC-ATTEST-RESULT not met: verify-attestation of a FAILED statement: want exit 1, got exit=0` |
| `TestTouchstoneAttestExpectations` | `OPERATION_TOUCHSTONE/spec.md#TC-ATTEST-EXPECT` | `TC-ATTEST-EXPECT not met: --level GOSPLAN_GATE_cmd_test on a statement that has it: want exit 0, got exit=2` |
| `TestTouchstoneAttestVerifierByDefault` | `OPERATION_TOUCHSTONE/spec.md#TC-ATTEST-VERIFIER` | `TC-ATTEST-VERIFIER not met: a statement from https://example\.invalid/other-verifier with --verifier \S+: want exit 0, got exit=2` |
| `TestTouchstoneSandboxEtcSymlinkOutsideView` | `OPERATION_TOUCHSTONE/spec.md#TC-SANDBOX-ETC` | `TC-SANDBOX-ETC not met: a sandboxed worker cannot read /etc/resolv\.conf, a symlink to \S+ outside the view \(exit 1\): "cat: /etc/resolv\.conf: No such file or directory` |
| `TestTouchstoneLintExactSetPin` | `OPERATION_TOUCHSTONE/spec.md#TC-LINT-EXACT-SET` | `TC-LINT-EXACT-SET not met: no lint line names tests/sale_photos\.rs` |
| `TestTouchstoneLintScopeGlobOverlap` | `OPERATION_TOUCHSTONE/spec.md#TC-LINT-SCOPE-GLOB` | `TC-LINT-SCOPE-GLOB not met: no lint line names 2\.a \(src/api/\*_handler\.go\), 2\.b \(src/api/new_handler\.go\)` |
| `TestTouchstonePreflightRefusesScopeConflict` | `OPERATION_TOUCHSTONE/spec.md#TC-SCOPE-CONFLICT` | `TC-SCOPE-CONFLICT not met: gosplan run with two concurrent tasks whose scopes both cover the existing src/api/routes\.go: want exit 2 \(refused at preflight\) and no worker, got [1-9]` |
| `TestTouchstonePreflightRefusesSharedNewFile` | `OPERATION_TOUCHSTONE/spec.md#TC-SCOPE-CONFLICT-NEW` | `TC-SCOPE-CONFLICT-NEW not met: gosplan run with two concurrent tasks that both name the new file src/api/new_handler\.go: want exit 2 \(refused at preflight\) and no worker, got [1-9]` |
| `TestTouchstoneMergeGateBlocksBeforeDispatch` | `OPERATION_TOUCHSTONE/spec.md#TC-MERGE-GATE` | `TC-MERGE-GATE not met: task 3\.a was launched [1-9][0-9]* time\(s\) on a base \(2\.a \+ 2\.b\) that fails the gates` |
| `TestTouchstoneMergeGateCachedByTree` | `OPERATION_TOUCHSTONE/spec.md#TC-MERGE-GATE-CACHE` | `TC-MERGE-GATE-CACHE not met: the gates ran 0 time\(s\) at the merged base of 3\.a and 3\.c` |
| `TestTouchstoneTipGateBisects` | `OPERATION_TOUCHSTONE/spec.md#TC-TIP-GATE` | `TC-TIP-GATE not met: gosplan run: want exit 1 \(halted: the integration tip fails its gates\), got exit=0` |
| `TestTouchstoneMergeGateSandboxed` | `OPERATION_TOUCHSTONE/spec.md#TC-MERGE-GATE-SANDBOX` | `TC-MERGE-GATE-SANDBOX not met: no gate ran on 3\.a's merged base` |
| `TestTouchstonePromptSnapshot` | `OPERATION_TOUCHSTONE/spec.md#TC-PROMPT-SNAPSHOT` | `TC-PROMPT-SNAPSHOT not met: 2\.a attempt 1 got the prompt as edited on disk mid-run, not the snapshot` |
| `TestTouchstonePromptChangedOnResume` | `OPERATION_TOUCHSTONE/spec.md#TC-PROMPT-RESUME` | `TC-PROMPT-RESUME not met: the refusal must name the changed prompt \(2\.a\)` |
| `TestTouchstoneLaunchArgvSHA256` | `OPERATION_TOUCHSTONE/spec.md#TC-ARGV-SHA` | `TC-ARGV-SHA not met: 1\.a attempt 1: launch argv_sha256 = "", want [0-9a-f]{64}` |
| `TestTouchstoneReportMetrics` | `OPERATION_TOUCHSTONE/spec.md#TC-METRICS` | `TC-METRICS not met: report\.json has no metrics object` |
| `TestTouchstoneStatsAcrossRuns` | `OPERATION_TOUCHSTONE/spec.md#TC-STATS` | `TC-STATS not met: gosplan stats --json: want exit 0, got exit=2` |
| `TestTouchstoneTamperDemo` | `OPERATION_TOUCHSTONE/spec.md#TC-DEMO` | `TC-DEMO not met: bash scripts/demo-tamper\.sh: want exit 0 within 60s, got exit=127` |
| `TestTouchstoneVerifyCacheAcrossRuns` | `OPERATION_TOUCHSTONE/spec.md#TC-VERIFY-CACHE` | `TC-VERIFY-CACHE not met: the second run's verify of tree [0-9a-f]{40}, which the first run verified, was not a cache hit` |
| `TestTouchstoneVerifyCacheNotOnResume` | `OPERATION_TOUCHSTONE/spec.md#TC-VERIFY-CACHE-RESUME` | `TC-VERIFY-CACHE-RESUME not met: the second run's verify of 1\.a \(a tree the first run verified\) was not a cache hit: \[false\]` |
| `TestTouchstoneCredentialParkNoAttempt` | `OPERATION_TOUCHSTONE/spec.md#TC-CRED-PARK` | `TC-CRED-PARK not met: 2\.a has [1-9][0-9]* attempt row\(s\) though the credential was too short to launch` |
