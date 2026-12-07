package mutation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVsbWrapStartsWrappedWithExactEnv(t *testing.T) {
	d := t.TempDir()
	rec := filepath.Join(d, "wrapped.rec")
	script := filepath.Join(d, "fake")
	body := "#!/bin/sh\nenv > '" + rec + ".env'\necho \"$@\" > '" + rec + ".argv'\n" +
		"out=\"\"; while [ $# -gt 0 ]; do if [ \"$1\" = -o ]; then out=\"$2\"; fi; shift; done\n" +
		"cp '" + canned(t, "counts.json") + "' \"$out\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	// gremlins itself must never be started directly when Wrap is set.
	gremlins, grec := fakeGremlins(t, canned(t, "counts.json"))
	o := opts(t, gremlins)

	var gotArgv []string
	var gotDir, gotCfg, gotOut string
	o.Wrap = func(argv []string, dir, cfgPath, outDir string) ([]string, []string, error) {
		gotArgv, gotDir, gotCfg, gotOut = argv, dir, cfgPath, outDir
		return append([]string{script, "WRAPPED"}, argv[1:]...), []string{"ONLY=1", "PATH=" + os.Getenv("PATH")}, nil
	}
	r := Run(context.Background(), o)
	if r.Status != StatusOK {
		t.Fatalf("%+v", r)
	}
	if _, err := os.Stat(grec + ".argv"); err == nil {
		t.Error("gremlins was started directly despite Wrap")
	}
	if len(gotArgv) == 0 || !filepath.IsAbs(gotArgv[0]) || filepath.Base(gotArgv[0]) != "gremlins" {
		t.Errorf("Wrap argv[0] = %q", gotArgv)
	}
	if gotDir == "" || !strings.HasSuffix(gotCfg, "gremlins.yaml") || gotOut != filepath.Dir(o.OutPath) {
		t.Errorf("Wrap inputs: dir=%q cfg=%q out=%q", gotDir, gotCfg, gotOut)
	}
	env, _ := os.ReadFile(rec + ".env")
	if !strings.Contains(string(env), "ONLY=1") || strings.Contains(string(env), "HOME=") {
		t.Errorf("env was not exactly the wrapped env:\n%s", env)
	}
	argv, _ := os.ReadFile(rec + ".argv")
	if !strings.HasPrefix(string(argv), "WRAPPED") {
		t.Errorf("wrapped argv not used: %s", argv)
	}
	if _, err := os.Stat(gotDir); err == nil {
		t.Error("mutation tree was not removed")
	}
}

func TestVsbWrapErrorIsStatusError(t *testing.T) {
	bin, _ := fakeGremlins(t, "")
	o := opts(t, bin)
	o.Wrap = func([]string, string, string, string) ([]string, []string, error) {
		return nil, nil, errors.New("gremlins is not inside the sandbox view")
	}
	r := Run(context.Background(), o)
	if r.Status != StatusError || !r.Advisory || !strings.Contains(r.Note, "not inside the sandbox view") {
		t.Fatalf("%+v", r)
	}
}
