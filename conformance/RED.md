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

The 22 OPERATION_TOUCHSTONE rows (the integrity core) were added on
2026-12-07 with `conformance/touchstone_test.go` and cleared on 2026-12-08
when the TOUCHSTONE integration branch (d8acd44) and its review fixes were
merged into main: in a fresh clone `run.sh --repeat 1` reported "green
141/141 ok, newly green 22, unexpected 0".

The 31 OPERATION_STAMINA rows (night shift: 32 clauses, `conformance/stamina_test.go`,
`stamina_park_test.go`, `stamina_answer_test.go`) were added on 2026-12-09 with the
operation's base. Each row pins the first failure of a test whose own task has not landed. The five
seam tests owned by task 4.a (`TestStaminaSeam*`) are pinned to their clause prefix only
(`NS-SEAM-... not met: `): their first assertion depends on two upstream tasks, so its text
changes as each lands, and a full-text pin would fail the verify of an upstream task for a
change it is meant to make. The prefix still tells a clause failure from an infra or control
failure.

| test | clause | expected failure |
|---|---|---|
| `TestStaminaVerifySocket` | `OPERATION_STAMINA/spec.md#NS-VERIFY-SOCKET` | `NS-VERIFY-SOCKET not met: with --sandbox-verify-socket the sandboxed verify command must reach the socket and the run exit 0, got exit=1 timedOut=false` |
| `TestStaminaVerifyEnv` | `OPERATION_STAMINA/spec.md#NS-VERIFY-ENV` | `NS-VERIFY-ENV not met: with --sandbox-verify-env NS_VERIFY_VAR the sandboxed verify command must see the variable and the run exit 0, got exit=1 timedOut=false` |
| `TestStaminaBaseGatesSandboxed` | `OPERATION_STAMINA/spec.md#NS-BASEGATE-SANDBOX` | `NS-BASEGATE-SANDBOX not met: with --sandbox on the base gates must run in the verify sandbox, where the operator's files do not exist, and the run exit 0; got exit 2, the gate read the operator's file \("base gate test: exit 7"\): true` |
| `TestStaminaCachePartitionShim` | `OPERATION_STAMINA/spec.md#NS-CACHE-SHIM` | `NS-CACHE-SHIM not met: a run whose orchestrator \(the sandbox shim\) is another binary than the first run's, with the same --gosplan-bin, got a verify cache hit on tree [0-9a-f]+: the partition does not cover the shim` |
| `TestStaminaEtcSocketRecheck` | `OPERATION_STAMINA/spec.md#NS-ETC-SOCKET` | `NS-ETC-SOCKET not met: 2\.a was launched after a unix socket appeared in the target of /etc/\S+, and its worker sees /etc/\S+/ns\.sock: the /etc socket check ran only at run start` |
| `TestStaminaEffort` | `OPERATION_STAMINA/spec.md#NS-EFFORT` | `NS-EFFORT not met: task 1\.a \(sidecar effort = "high"\), attempt 1: the claude argv does not have "--effort high" after "--model sonnet"` |
| `TestStaminaScopeMount` | `OPERATION_STAMINA/spec.md#NS-SCOPE-MOUNT` | `NS-SCOPE-MOUNT not met: a sandboxed task with scope \["src/\*\*"\] created other/new\.txt, outside its scope: want the write to fail with "Read-only file system", got exit 0` |
| `TestStaminaResultFileEnv` | `OPERATION_STAMINA/spec.md#NS-RESULT-ENV` | `NS-RESULT-ENV not met: sandbox off: task 1\.a attempt 1: GOSPLAN_RESULT_FILE is "", want \S+/runs/[0-9a-f-]+/results/1\.a\.1/result\.json` |
| `TestStaminaNotifyLog` | `OPERATION_STAMINA/spec.md#NS-NOTIFY-LOG` | `NS-NOTIFY-LOG not met: runs/[0-9a-f-]+/notify\.jsonl does not exist after a run in which 1\.a blocked and that ended halted: want one task_blocked and one run_finished line` |
| `TestStaminaNotifyCmd` | `OPERATION_STAMINA/spec.md#NS-NOTIFY-CMD` | `NS-NOTIFY-CMD not met: --notify-cmd PROG never ran in a run in which 1\.a blocked and that ended halted: it left no record` |
| `TestStaminaPeakRecorded` | `OPERATION_STAMINA/spec.md#NS-MEM-PEAK` | `NS-MEM-PEAK not met: the verify of 1\.a attempt 1 ran its gate command and left no peaks\.jsonl beside the gate's log` |
| `TestStaminaParkRecorded` | `OPERATION_STAMINA/spec.md#NS-PARK-RECORD` | `NS-PARK-RECORD not met: no .park. event of kind credential, state begin, within 20s` |
| `TestStaminaParkMax` | `OPERATION_STAMINA/spec.md#NS-PARK-MAX` | `NS-PARK-MAX not met: the run was still going 45s after it started with --max-park 6s and a credential that never comes` |
| `TestStaminaDiskSoftFloor` | `OPERATION_STAMINA/spec.md#NS-DISK-SOFT` | `NS-DISK-SOFT not met: 2\.b's worker started [0-9]+ ms before the ballast was removed` |
| `TestStaminaInfraBackoff` | `OPERATION_STAMINA/spec.md#NS-INFRA-BACKOFF` | `NS-INFRA-BACKOFF not met: the launcher came back 8s after the first failed launch; with --infra-backoff-base 2s the failures must back off and the run complete \(exit 0\), got exit [0-9]+` |
| `TestStaminaVerifierBackoff` | `OPERATION_STAMINA/spec.md#NS-VERIFIER-BACKOFF` | `NS-VERIFIER-BACKOFF not met: a could-not-verify result \(the verify process exited 2\) began no .park. of kind verifier` |
| `TestStaminaAbortSweep` | `OPERATION_STAMINA/spec.md#NS-ABORT-SWEEP` | `NS-ABORT-SWEEP not met: a process holding this run's attempt nonce \(a worker's child in its own session, pid [0-9]+\) was still alive 20s after the run aborted` |
| `TestStaminaVerifySlots` | `OPERATION_STAMINA/spec.md#NS-VERIFY-SLOTS` | `NS-VERIFY-SLOTS not met: with the default --verify-slots 1, [0-9]+ gate runs \(verifies and the tip gate\) were in flight at once` |
| `TestStaminaFirstVerifyAlone` | `OPERATION_STAMINA/spec.md#NS-MEM-FIRST-ALONE` | `NS-MEM-FIRST-ALONE not met: the first gate run of a fresh state dir \(.*, no recorded peak\) overlapped [0-9]+ other gate run\(s\)` |
| `TestStaminaMemAdmission` | `OPERATION_STAMINA/spec.md#NS-MEM-ADMIT, OPERATION_STAMINA/spec.md#NS-OVERLOAD-PARK` | `NS-MEM-ADMIT not met: with MemAvailable 16 MiB, --mem-reserve 1 and the gate's recorded peak about 64 MiB, run 2 started the gate -?[0-9]+ ms after 1\.a's worker ended` |
| `TestStaminaAnswerLive` | `OPERATION_STAMINA/spec.md#NS-ANSWER-LIVE` | `NS-ANSWER-LIVE not met: the run ended \(exit 1\) when 1\.a blocked, with --answer-wait 60s and no answer yet: it must stay running until the answer or the deadline` |
| `TestStaminaAnswerWait` | `OPERATION_STAMINA/spec.md#NS-ANSWER-WAIT` | `NS-ANSWER-WAIT not met: --answer-wait 5s: the run finished [0-9.]+s after 1\.a blocked, want at least 5s \(the answer wait\)` |
| `TestStaminaAnswerChain` | `OPERATION_STAMINA/spec.md#NS-ANSWER-CHAIN` | `NS-ANSWER-CHAIN not met: the run ended \(exit 1\) when 1\.a blocked for the first time, with --answer-wait 60s: no chain of answers can be given to it` |
| `TestStaminaAnswerGated` | `OPERATION_STAMINA/spec.md#NS-ANSWER-GATED` | `NS-ANSWER-GATED not met: no live run to refuse an answer on: the run ended \(exit 1\) when 1\.a blocked, with --answer-wait 60s; the path gate must refuse an answer to a blocked task of a running run` |
| `TestStaminaResultFile` | `OPERATION_STAMINA/spec.md#NS-RESULT-FILE` | `NS-RESULT-FILE not met: \(a\) a worker that committed, wrote a result file with status blocked and question "which port\?", and ended with a plain message: 1\.a is passed "", want blocked "GOSPLAN_BLOCKED: which port\?"` |
| `TestStaminaSeamParkNotify` | `OPERATION_STAMINA/spec.md#NS-SEAM-PARK-NOTIFY` | `NS-SEAM-PARK-NOTIFY not met: ` |
| `TestStaminaSeamNotifyAnswer` | `OPERATION_STAMINA/spec.md#NS-SEAM-NOTIFY-ANSWER` | `NS-SEAM-NOTIFY-ANSWER not met: ` |
| `TestStaminaSeamResultSandbox` | `OPERATION_STAMINA/spec.md#NS-SEAM-RESULT-SANDBOX` | `NS-SEAM-RESULT-SANDBOX not met: ` |
| `TestStaminaSeamPeaksAdmit` | `OPERATION_STAMINA/spec.md#NS-SEAM-PEAKS-ADMIT` | `NS-SEAM-PEAKS-ADMIT not met: ` |
| `TestStaminaSeamAnswerMetrics` | `OPERATION_STAMINA/spec.md#NS-SEAM-ANSWER-METRICS` | `NS-SEAM-ANSWER-METRICS not met: ` |
| `TestStaminaDocs` | `OPERATION_STAMINA/spec.md#NS-DOCS` | `NS-DOCS not met: docs/gosplan-run\.md does not name --verify-slots, a flag of .gosplan run.` |
