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
operation's base and cleared on 2026-12-11 when the STAMINA integration (run
20261210-052743-c758 through 2.a, then 3.a and 4.a done by hand under the same gates,
and the merge review fixes) was merged into main: in a fresh clone `run.sh --repeat 1`
reported "green 163/163 ok, red 0/31, newly green 31, unexpected 0".

| test | clause | expected failure |
|---|---|---|
