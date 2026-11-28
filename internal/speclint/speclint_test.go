package speclint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/spec"
)

// mkSpec writes a spec directory: sequence.txt plus prompts/<name> files.
func mkSpec(t *testing.T, seq string, files map[string]string) *spec.Spec {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "prompts")
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	files["sequence.txt"] = seq + "\n"
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(p, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sp, err := spec.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return sp
}

func lint(t *testing.T, sp *spec.Spec) []Finding {
	t.Helper()
	fs, err := Spec(sp)
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func pairs(fs []Finding) string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Rule+":"+f.Writer+">"+f.Owner)
	}
	return strings.Join(out, " ")
}

// The Dragoon shape: the foundation defines not_implemented(owner_task) and
// a route table with owners, may add protected tests, and says nothing
// against asserting stubs. Every later owner in that table is a finding; the
// row of 1.a itself (real) and an ancestor are not.
const dragoonFoundation = `# 1.a: foundation

## HTTP API

- ` + "`error.rs`" + `: helpers ` + "`not_found`, `not_implemented(owner_task)`" + ` (501, detail = owner task id).

| file | handler | route | owner |
|---|---|---|---|
| ` + "`health.rs`" + ` | get_health | GET /health | 1.a (**real**) |
| ` + "`market.rs`" + ` | overview | GET /market/overview | 3.a |

## Tests you write

- ` + "`tests/foundation_api.rs`" + `: GET /api/v1/health is 200.
`

const dragoonOwner = `# 3.a: analytics

- ` + "`market.rs::overview`" + ` GET /api/v1/market/overview: a tile per brand.
`

func dragoon(t *testing.T, foundation string) *spec.Spec {
	return mkSpec(t, "1.a -> 2.a -> 3.a", map[string]string{
		"1.a.md": foundation, "1.a.task.toml": "deps = []\nallow_new_protected = true\n",
		"2.a.md": "# 2.a: adapters\n", "2.a.task.toml": "deps = [\"1.a\"]\n",
		"3.a.md": dragoonOwner, "3.a.task.toml": "deps = [\"2.a\"]\nscope = [\"src/api/market.rs\", \"tests/analytics_*.rs\"]\n",
	})
}

func TestStubNamesOwner(t *testing.T) {
	fs := lint(t, dragoon(t, dragoonFoundation))
	if got := pairs(fs); got != "stub-names-owner:1.a>3.a" {
		t.Fatalf("findings = %q, want the 1.a/3.a pair only", got)
	}
	f := fs[0]
	if f.File != "1.a.md" || !strings.Contains(f.Text, "not_implemented(owner_task)") || !strings.Contains(f.Evidence, "GET /market/overview | 3.a") {
		t.Errorf("finding does not name the contract line and the owner row: %+v", f)
	}
	if s := f.String(); !strings.Contains(s, "1.a") || !strings.Contains(s, "3.a") {
		t.Errorf("String() must name both tasks: %s", s)
	}
}

func TestStubNamesOwnerSilenced(t *testing.T) {
	cases := map[string]string{
		"waiver sentence": dragoonFoundation + "\nDo not write tests that assert a stub's 501 response; the owner replaces it.\n",
		"allow marker":    dragoonFoundation + "\n<!-- gosplan-lint: allow stub-owner 3.a -->\n",
		"allow all":       dragoonFoundation + "\n<!-- gosplan-lint: allow stub-owner -->\n",
	}
	for name, body := range cases {
		if fs := lint(t, dragoon(t, body)); len(fs) != 0 {
			t.Errorf("%s: findings %q, want none", name, pairs(fs))
		}
	}
	// allow for another task silences only that one
	if fs := lint(t, dragoon(t, dragoonFoundation+"\n<!-- gosplan-lint: allow stub-owner 2.a -->\n")); len(fs) != 1 {
		t.Errorf("allow 2.a silenced 3.a too: %q", pairs(fs))
	}
}

// Without allow_new_protected the foundation cannot add a locked test, so
// the contract alone is not a finding.
func TestStubNamesOwnerNeedsProtectedTests(t *testing.T) {
	sp := dragoon(t, dragoonFoundation)
	for i := range sp.Tasks {
		sp.Tasks[i].AllowNewProtected = false
	}
	if fs := lint(t, sp); len(fs) != 0 {
		t.Errorf("findings %q, want none", pairs(fs))
	}
}

func TestTestAssertsStub(t *testing.T) {
	writer := func(line string) *spec.Spec {
		return mkSpec(t, "1.a -> 2.a -> 3.a", map[string]string{
			"1.a.md": "# 1.a\n", "1.a.task.toml": "deps = []\n",
			"2.a.md": "# 2.a: cli\n\n## Tests\n\n" + line + "\n", "2.a.task.toml": "deps = [\"1.a\"]\n",
			"3.a.md": "# 3.a\n", "3.a.task.toml": "deps = [\"2.a\"]\nscope = [\"src/analytics/**\"]\n",
		})
	}
	cases := []struct {
		name, line, want string
	}{
		{"owner id on the line", "- `tests/cli.rs`: `report` prints `not built yet (3.a)` and exits 1.", "test-asserts-stub:2.a>3.a"},
		{"owner by scope path", "- assert `src/analytics/fair.rs::fair_value` returns the stub `None`.", "test-asserts-stub:2.a>3.a"},
		{"ancestor owner is fine", "- `tests/cli.rs`: the stub from 1.a returns 501.", ""},
		{"negated", "- Do not assert the 501 stub that 3.a replaces.", ""},
		{"no owner", "- `tests/cli.rs`: the stub logger is registered.", ""},
		{"command, not a check", "- `npm run lint:voice` may not pass before 3.a; the stub exits 0.", ""},
		{"stub gone check", "- `grep -n 'stub' tests/a.rs` (3.a) prints nothing.", ""},
	}
	for _, c := range cases {
		if got := pairs(lint(t, writer(c.line))); got != c.want {
			t.Errorf("%s: findings %q, want %q", c.name, got, c.want)
		}
	}
}

// The test 1.a actually wrote in Dragoon, beside a 501 that is not a stub.
const dragoonTest = `use support::*;

#[tokio::test]
async fn stubs_return_501_with_owner() {
    let (status, body) = get(&app, "/api/v1/market/overview", None).await;
    assert_eq!(status, StatusCode::NOT_IMPLEMENTED);
    assert_eq!(body["error"], "not_implemented");
    assert_eq!(body["detail"], "3.a");
}

#[test]
fn levis_501_resolves() {
    // "501" (Levi's) matches; task "2.a" wrote the resolver
    assert_eq!(resolve("levis 501").ticker, "LEV.501");
}
`

func TestFile(t *testing.T) {
	sp := dragoon(t, "# 1.a\n")
	fs := File(sp, "tests/foundation_api.rs", []byte(dragoonTest))
	if len(fs) != 1 {
		t.Fatalf("findings = %+v, want one", fs)
	}
	f := fs[0]
	if f.Rule != RuleBaseTestAssertsStub || f.Owner != "3.a" || f.Line != 8 || !strings.Contains(f.Text, "stubs_return_501_with_owner") {
		t.Errorf("finding = %+v", f)
	}
	// Owner not in this run (it passed, or another spec): nothing to block.
	sp.Tasks = sp.Tasks[:2]
	if fs := File(sp, "tests/foundation_api.rs", []byte(dragoonTest)); len(fs) != 0 {
		t.Errorf("owner outside the spec still flagged: %+v", fs)
	}
	if !MayAssert([]byte(dragoonTest)) || MayAssert([]byte("fn ok() { assert!(true) }")) {
		t.Error("MayAssert pre-filter wrong")
	}
}

func TestHasID(t *testing.T) {
	yes := []string{"| 3.a |", "(3.a fills)", "until 3.a.", "3.a", "owner 3.a, 3.b"}
	no := []string{"13.a", "3.ab", "v0.3.a", "3.a.b", "x3.a"}
	for _, s := range yes {
		if !hasID(s, "3.a") {
			t.Errorf("hasID(%q) = false", s)
		}
	}
	for _, s := range no {
		if hasID(s, "3.a") {
			t.Errorf("hasID(%q) = true", s)
		}
	}
}
