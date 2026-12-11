package notify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// After a torn notify.jsonl (a crash mid-line), the next line starts on a
// line of its own in the file, but the notify command's stdin is the line
// alone: it never starts with the padding newline.
func TestNotifyCmdStdinAfterTornFile(t *testing.T) {
	rec := t.TempDir()
	prog := script(t, "save.sh", "cat > '"+rec+"'/$$.in\n")
	f := newFx(t, with(0), func(c *Config) { c.NotifyCmd = prog })
	if err := os.WriteFile(f.cfg.NotifyPath, []byte(`{"schema":"gosplan.notify/v1","seq":1,"kind":"tor`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.threeNoted()
	f.finish()
	ins, _ := filepath.Glob(filepath.Join(rec, "*.in"))
	if len(ins) == 0 {
		t.Fatalf("the notify command never ran; stderr %q", f.std.String())
	}
	for _, p := range ins {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(b), "{") || strings.Count(string(b), "\n") != 1 {
			t.Errorf("stdin of one delivery %q: want exactly one JSON line, no padding", b)
		}
	}
	raw, _ := os.ReadFile(f.cfg.NotifyPath)
	if !strings.Contains(string(raw), `"kind":"tor`+"\n{") {
		t.Errorf("notify.jsonl %q: the first new line must start on a line of its own after the torn tail", raw)
	}
}
