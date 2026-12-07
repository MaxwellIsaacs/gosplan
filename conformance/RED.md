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
24, unexpected 0". The 9 rows below are OPERATION_BODYGUARD's (worker
sandbox, D7a); each fails with its clause id followed by "not met", both
before the `--sandbox` flag exists and while it exists without the behaviour.

| test | clause | expected failure |
|---|---|---|
| `TestSandboxRunE2E` | `OPERATION_BODYGUARD/spec.md#SB-RUN-E2E` | `SB-(RUN-E2E|WS-CLONE) not met` |
| `TestSandboxHidesOperatorFiles` | `OPERATION_BODYGUARD/spec.md#SB-FS-HIDDEN` | `SB-FS-HIDDEN not met` |
| `TestSandboxStateNotWritable` | `OPERATION_BODYGUARD/spec.md#SB-FS-STATE` | `SB-FS-STATE not met` |
| `TestSandboxProjectRepoUntouched` | `OPERATION_BODYGUARD/spec.md#SB-GIT-PROJECT` | `SB-GIT-PROJECT not met` |
| `TestSandboxKillsEscapedChild` | `OPERATION_BODYGUARD/spec.md#SB-KILL` | `SB-KILL not met` |
| `TestSandboxNoHostCodeFromWorkspace` | `OPERATION_BODYGUARD/spec.md#SB-GIT-SMUDGE` | `SB-GIT-SMUDGE not met` |
| `TestSandboxWorkerEnv` | `OPERATION_BODYGUARD/spec.md#SB-ENV` | `SB-ENV not met` |
| `TestSandboxRefusesWhenUnavailable` | `OPERATION_BODYGUARD/spec.md#SB-PROBE` | `SB-PROBE not met` |
| `TestSandboxOffIsRecorded` | `OPERATION_BODYGUARD/spec.md#SB-OFF` | `SB-OFF not met` |

The 19 rows below are OPERATION_IRONCLAD's (the complete sandbox: D7a +
D7b + D7c); each fails with its clause id followed by "not met", both
before the `--sandbox*` flags exist and while they exist without the
behaviour.

| test | clause | expected failure |
|---|---|---|
| `TestIroncladDefaultOn` | `OPERATION_IRONCLAD/spec.md#IC-DEFAULT` | `IC-DEFAULT not met` |
| `TestIroncladCredentialFromFile` | `OPERATION_IRONCLAD/spec.md#IC-CRED` | `IC-CRED not met` |
| `TestIroncladCredentialExpiredRefused` | `OPERATION_IRONCLAD/spec.md#IC-CRED` | `IC-CRED not met` |
| `TestIroncladSecretsNotInArgvOrState` | `OPERATION_IRONCLAD/spec.md#IC-ARGV` | `IC-ARGV not met` |
| `TestIroncladAttestKeyHidden` | `OPERATION_IRONCLAD/spec.md#IC-KEY` | `IC-KEY not met` |
| `TestIroncladSiblingWorkspacesHidden` | `OPERATION_IRONCLAD/spec.md#IC-SIBLING` | `IC-SIBLING not met` |
| `TestIroncladVerifyCommandsSandboxed` | `OPERATION_IRONCLAD/spec.md#IC-VERIFY-FS` | `IC-VERIFY-FS not met` |
| `TestIroncladVerifyKillsEscapedChild` | `OPERATION_IRONCLAD/spec.md#IC-VERIFY-KILL` | `IC-VERIFY-KILL not met` |
| `TestIroncladNetPastaBlocksHost` | `OPERATION_IRONCLAD/spec.md#IC-NET-LOOPBACK` | `IC-NET-LOOPBACK not met` |
| `TestIroncladNetAbstractSocketHidden` | `OPERATION_IRONCLAD/spec.md#IC-NET-ABSTRACT` | `IC-NET-ABSTRACT not met` |
| `TestIroncladNetAutoNoHostFallback` | `OPERATION_IRONCLAD/spec.md#IC-NET-AUTO` | `IC-NET-AUTO not met` |
| `TestIroncladTasksLimit` | `OPERATION_IRONCLAD/spec.md#IC-LIMITS` | `IC-LIMITS not met` |
| `TestIroncladRefusesExposingProtectedPaths` | `OPERATION_IRONCLAD/spec.md#IC-RO-REFUSE` | `IC-RO-REFUSE not met` |
| `TestIroncladNoHostSockets` | `OPERATION_IRONCLAD/spec.md#IC-SOCKETS` | `IC-SOCKETS not met` |
| `TestIroncladNetNoInbound` | `OPERATION_IRONCLAD/spec.md#IC-NET-INBOUND` | `IC-NET-INBOUND not met` |
| `TestIroncladKeyringIsolated` | `OPERATION_IRONCLAD/spec.md#IC-KEYRING` | `IC-KEYRING not met` |
| `TestIroncladVerifyNetPasta` | `OPERATION_IRONCLAD/spec.md#IC-VERIFY-NET` | `IC-VERIFY-NET not met` |
| `TestIroncladVerifyCommandsIsolated` | `OPERATION_IRONCLAD/spec.md#IC-VERIFY-ISOLATION` | `IC-VERIFY-ISOLATION not met` |
| `TestIroncladRefusesSocketDirs` | `OPERATION_IRONCLAD/spec.md#IC-RO-REFUSE` | `IC-RO-REFUSE not met` |
