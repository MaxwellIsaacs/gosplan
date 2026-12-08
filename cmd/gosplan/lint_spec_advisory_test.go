package main

import (
	"strings"
	"testing"
)

// TestLintSpecScopeConflictAndAdvisory: `gosplan lint-spec --project` exits
// 1 on a concrete scope conflict (two concurrent tasks covering a file of
// the base tree) and prints an exact-set pin as an advisory lint line
// without changing its exit status.
func TestLintSpecScopeConflictAndAdvisory(t *testing.T) {
	f := runNewFix(t, "e2e-spec")
	f.mustExit(f.exec(nil, "lint-spec", "--spec", f.spec, "--project", f.project), 0)

	// 2.a and 2.b both depend on 1.a only: they run at the same time.
	write(t, f.spec, "prompts/2.a.task.toml", "scope = [\"fake-2.a.txt\", \"README\"]\nallow_new_protected = true\n")
	write(t, f.spec, "prompts/2.b.task.toml", "scope = [\"fake-2.b.txt\", \"READ*\"]\nallow_new_protected = true\n")
	res := f.exec(nil, "lint-spec", "--spec", f.spec, "--project", f.project)
	f.mustExit(res, 1)
	if !strings.Contains(res.stdout, "2.a: scope conflict: tasks 2.a (README) and 2.b (READ*) can run at the same time and both cover README") {
		t.Errorf("scope conflict missing:\n%s", res.stdout)
	}
	// Without --project there is no base tree: no conflict to report.
	f.mustExit(f.exec(nil, "lint-spec", "--spec", f.spec), 0)
	write(t, f.spec, "prompts/2.b.task.toml", "scope = [\"fake-2.b.txt\"]\nallow_new_protected = true\n")

	// An exact-set pin at the base, grown by 2.a: advisory only.
	write(t, f.project, "migrations/502_sale_photos.sql", "CREATE TABLE a (id INTEGER);\n")
	write(t, f.project, "migrations/503_sale_photos_index.sql", "CREATE INDEX b ON a (id);\n")
	write(t, f.project, "tests/sale_photos.rs", "#[test]\nfn order() {\n    assert_eq!(applied, vec![502, 503]);\n}\n")
	git(t, f.project, "add", "migrations", "tests")
	git(t, f.project, "commit", "-q", "-m", "pin")
	write(t, f.spec, "prompts/2.a.task.toml", "scope = [\"fake-2.a.txt\", \"migrations/601_*.sql\"]\nallow_new_protected = true\n")
	res = f.exec(nil, "lint-spec", "--spec", f.spec, "--project", f.project)
	f.mustExit(res, 0)
	if !strings.Contains(res.stdout, "lint: 2.a: exact-set-pin: tests/sale_photos.rs:3 pins applied to exactly [502 503]; task 2.a adds migrations/601_*.sql") {
		t.Errorf("advisory line missing:\n%s", res.stdout)
	}
}
