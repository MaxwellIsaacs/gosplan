package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MaxwellIsaacs/gosplan/internal/spec"
)

func writeLintSpec(t *testing.T, files map[string]string) *spec.Spec {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, "prompts", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sp, err := spec.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return sp
}

func TestLint(t *testing.T) {
	sp := writeLintSpec(t, map[string]string{
		"sequence.txt": "1.a -> (2.a || 2.b)\n",
		"1.a.md": "# 1.a\n\n## Tests you write\n\n- `GET /api/v1/directory` returns 501 until 2.a.\n" +
			"- `health` returns 200.\n\n## Files you may change\n\n`src/**`, `tests/foundation_*.rs`.\n",
		"1.a.task.toml": `scope = ["src/**", "tests/foundation_*.rs"]` + "\nallow_new_protected = true\n",
		"2.a.md":        "# 2.a\n\nWrite DONE.md when finished.\n\n## Files you may change\n\nOnly `src/api/{dir,list}.rs` and `src/db/dir.rs`. Do not edit `src/lib.rs`.\n",
		"2.a.task.toml": `scope = ["src/api/dir.rs", "src/db/dir.rs", "Cargo.lock", "tests/dir.rs"]` + "\n",
		"2.b.md":        "# 2.b\n\n## Tests\n\n- a bad key exits 1.\n",
		"2.b.task.toml": `scope = ["src/b.rs", "Cargo.lock"]` + "\n",
	})
	var got []string
	for _, f := range Lint(sp) {
		got = append(got, f.String())
	}
	all := strings.Join(got, "\n")
	for _, want := range []string{
		`1.a: line 5: a test asserts placeholder behaviour ("501")`,
		"2.a: line 3 mentions DONE.md",
		"2.a: prompt lists `src/api/{dir,list}.rs` under its files but scope does not cover it",
		"2.a: adds tests but the sidecar lacks allow_new_protected = true",
		"2.a: scope entry Cargo.lock is shared by 2.a, 2.b",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("missing finding %q in:\n%s", want, all)
		}
	}
	for _, bad := range []string{"src/lib.rs", "exits 1", "health"} {
		if strings.Contains(all, bad) {
			t.Errorf("false positive %q in:\n%s", bad, all)
		}
	}
	if len(got) != 5 {
		t.Errorf("got %d findings, want 5:\n%s", len(got), all)
	}
}
