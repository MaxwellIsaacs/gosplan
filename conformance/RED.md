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
"green 113/113 ok, newly green 28, unexpected 0" on the merged tree. There
is no row now.

| test | clause | expected failure |
|---|---|---|
