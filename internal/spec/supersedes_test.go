package spec

import (
	"reflect"
	"strings"
	"testing"
)

func TestSidecarSupersedesTests(t *testing.T) {
	dir := writeSpec(t, "1.a", map[string]string{
		"1.a.task.toml": "scope = [\"src/**\"]\nsupersedes_tests = [\"tests/test_stub.py\", \"pkg/**/*_test.go\"]\n",
	})
	sp, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"tests/test_stub.py", "pkg/**/*_test.go"}
	if !reflect.DeepEqual(sp.Tasks[0].SupersedesTests, want) {
		t.Fatalf("supersedes_tests = %#v, want %#v", sp.Tasks[0].SupersedesTests, want)
	}
	if len(sp.Warnings) != 0 {
		t.Fatalf("supersedes_tests is a known key, warnings = %v", sp.Warnings)
	}

	// An empty list is the same as none.
	dir = writeSpec(t, "1.a", map[string]string{"1.a.task.toml": "supersedes_tests = []\n"})
	if sp, err = Load(dir); err != nil || sp.Tasks[0].SupersedesTests != nil {
		t.Fatalf("empty: %#v %v", sp.Tasks[0].SupersedesTests, err)
	}

	// A bad glob is refused at import, before anything runs.
	dir = writeSpec(t, "1.a", map[string]string{"1.a.task.toml": "supersedes_tests = [\"pkg/[\"]\n"})
	if _, err = Load(dir); err == nil || !strings.Contains(err.Error(), "supersedes_tests") {
		t.Fatalf("bad glob: err = %v", err)
	}
}
