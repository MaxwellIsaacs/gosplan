package verify

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MaxwellIsaacs/gosplan/internal/gitx"
)

func TestMeasureCap(t *testing.T) {
	if got := MeasureCap(400 * time.Second); got != 800*time.Second {
		t.Errorf("cap(400s) = %s", got)
	}
	if got := MeasureCap(10 * time.Second); got != 20*time.Second {
		t.Errorf("cap(10s) = %s", got)
	}
	if got := MeasureCap(30 * time.Minute); got != 40*time.Minute {
		t.Errorf("cap(30m) = %s", got)
	}
}

func TestRunBaseGates(t *testing.T) {
	f := newFixture(t, "[verify]\ntest = \"true\"\n", map[string]string{"ok.txt": "x", "lint.sh": "echo bad >&2; exit 1\n"})
	cmds := []Command{
		{Name: "test", Shell: "test -f ok.txt && echo $HOME", Timeout: time.Minute},
		{Name: "lint", Shell: "sh lint.sh", Timeout: time.Minute},
	}
	logs := t.TempDir() + "/logs"
	res, err := RunBaseGates(context.Background(), gitx.Repo{Dir: f.dir}, f.base, cmds, logs)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || res[0].ExitCode != 0 || res[0].Name != "test" || res[1].ExitCode != 1 || res[1].TimedOut {
		t.Fatalf("results = %+v", res)
	}
	b, _ := os.ReadFile(res[1].Log)
	if !strings.Contains(string(b), "bad") {
		t.Errorf("log %s = %q", res[1].Log, b)
	}
	home, _ := os.ReadFile(res[0].Log)
	if strings.Contains(string(home), os.Getenv("HOME")+"\n") {
		t.Errorf("gate saw the real HOME: %q", home)
	}
}

func TestRunBaseGatesMeasuresSlowGate(t *testing.T) {
	f := newFixture(t, "[verify]\ntest = \"true\"\n", nil)
	res, err := RunBaseGates(context.Background(), gitx.Repo{Dir: f.dir}, f.base,
		[]Command{{Name: "test", Shell: "sleep 1", Timeout: 700 * time.Millisecond}}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if res[0].ExitCode != 0 || res[0].TimedOut || res[0].Duration < time.Second {
		t.Errorf("slow gate not measured past its timeout: %+v", res[0])
	}
}

func TestRunBaseGatesCancelled(t *testing.T) {
	f := newFixture(t, "[verify]\ntest = \"true\"\n", nil)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	_, err := RunBaseGates(ctx, gitx.Repo{Dir: f.dir}, f.base,
		[]Command{{Name: "test", Shell: "sleep 30", Timeout: time.Minute}}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Errorf("err = %v", err)
	}
}
