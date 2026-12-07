package window

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCredProberDir(t *testing.T) {
	tmp := t.TempDir()
	cwd, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(tmp, "pwd.txt")
	bin := filepath.Join(tmp, "claude")
	script := "#!/bin/sh\npwd -P > '" + rec + "'\necho '{\"result\":\"ok\"}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	p := Prober{ClaudeBin: bin, Dir: cwd, Env: []string{"PATH=" + os.Getenv("PATH")}}
	if _, err := p.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != cwd+"\n" {
		t.Fatalf("child ran in %q, want %q", got, cwd)
	}
}
