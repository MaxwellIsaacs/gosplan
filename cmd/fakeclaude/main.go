// Package main is the fake `claude` binary: a test double that replays
// scenarios and makes git commits. Test double. Never used in production.
// Makes no network calls.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const usageText = "You are currently using your subscription to power your Claude Code usage\n\nCurrent session: 43% used · resets Oct 27, 10:20pm (America/New_York)\nCurrent week (all models): 11% used · resets Oct 31, 5pm (America/New_York)\nCurrent week (Fable): 0% used · resets Oct 31, 4:59pm (America/New_York)\n\nWhat's contributing to your limits usage?"

type step struct {
	Op       string          `json:"op"`
	Path     string          `json:"path"`
	Content  string          `json:"content"`
	Message  string          `json:"message"`
	Line     json.RawMessage `json:"line"`
	MS       int             `json:"ms"`
	Seconds  int             `json:"seconds"`
	Subtype  string          `json:"subtype"`
	Result   string          `json:"result"`
	IsError  bool            `json:"is_error"`
	NumTurns *int            `json:"num_turns"`
	Cost     *float64        `json:"cost"`
	Code     int             `json:"code"`
}

type scenario struct {
	Attempts map[string][]step `json:"attempts"`
}

type args struct {
	prompt    string
	sessionID string
}

// parseArgs reads argv leniently: only -p and --session-id matter, every
// other flag (with or without a value) is ignored.
func parseArgs(argv []string) args {
	var a args
	for i := 0; i < len(argv); i++ {
		switch argv[i] {
		case "-p", "--print":
			if i+1 < len(argv) && !strings.HasPrefix(argv[i+1], "--") {
				a.prompt = argv[i+1]
				i++
			}
		case "--session-id":
			if i+1 < len(argv) {
				a.sessionID = argv[i+1]
				i++
			}
		}
	}
	return a
}

func emit(v any) {
	b, _ := json.Marshal(v)
	// One write per line so it is flushed immediately.
	os.Stdout.Write(append(b, '\n'))
}

func main() {
	a := parseArgs(os.Args[1:])
	if a.prompt == "/usage" {
		text := usageText
		if v := os.Getenv("FAKECLAUDE_USAGE_TEXT"); v != "" {
			text = v
		}
		emit(map[string]any{
			"type": "result", "subtype": "success", "is_error": false,
			"num_turns": 0, "total_cost_usd": 0, "local_command": "usage", "result": text,
		})
		return
	}

	task := os.Getenv("NR_TASK")
	attempt := os.Getenv("NR_ATTEMPT")
	if attempt == "" {
		attempt = "1"
	}
	steps, err := loadSteps(task, attempt)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude:", err)
		os.Exit(2)
	}
	for _, s := range steps {
		if err := run(s, a, task); err != nil {
			fmt.Fprintln(os.Stderr, "fakeclaude:", err)
			os.Exit(1)
		}
	}
}

func defaultSteps(task string) []step {
	name := "fake-" + task + ".txt"
	return []step{
		{Op: "emit_init"},
		{Op: "write", Path: name, Content: "fake work for " + task + "\n"},
		{Op: "commit", Message: "fake: work for " + task},
		{Op: "result", Subtype: "success", Result: "done"},
	}
}

func loadSteps(task, attempt string) ([]step, error) {
	dir := os.Getenv("FAKECLAUDE_SCENARIOS")
	if dir == "" {
		return defaultSteps(task), nil
	}
	b, err := os.ReadFile(filepath.Join(dir, task+".json"))
	if os.IsNotExist(err) {
		return defaultSteps(task), nil
	}
	if err != nil {
		return nil, err
	}
	var sc scenario
	if err := json.Unmarshal(b, &sc); err != nil {
		return nil, fmt.Errorf("parse scenario: %w", err)
	}
	if s, ok := sc.Attempts[attempt]; ok {
		return s, nil
	}
	return sc.Attempts["*"], nil
}

func run(s step, a args, task string) error {
	switch s.Op {
	case "emit_init":
		emit(map[string]any{"type": "system", "subtype": "init", "session_id": a.sessionID, "model": "fake"})
	case "emit":
		os.Stdout.Write(append([]byte(compact(s.Line)), '\n'))
	case "write":
		return writeFile(s.Path, []byte(s.Content))
	case "commit":
		return gitCommit(s.Message)
	case "sleep_ms":
		time.Sleep(time.Duration(s.MS) * time.Millisecond)
	case "hang":
		for {
			time.Sleep(time.Hour)
		}
	case "spawn_sleeper":
		cmd := exec.Command("sleep", strconv.Itoa(s.Seconds))
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		return cmd.Start()
	case "write_env":
		env := os.Environ()
		sort.Strings(env)
		return writeFile(s.Path, []byte(strings.Join(env, "\n")+"\n"))
	case "result":
		turns, cost := 1, 0.0030338700000000006
		if s.NumTurns != nil {
			turns = *s.NumTurns
		}
		if s.Cost != nil {
			cost = *s.Cost
		}
		sub := s.Subtype
		if sub == "" {
			sub = "success"
		}
		res := s.Result
		if res == "" && sub == "success" {
			res = "ok"
		}
		emit(map[string]any{
			"type": "result", "subtype": sub, "is_error": s.IsError,
			"duration_ms": 1484, "duration_api_ms": 1310, "num_turns": turns,
			"result": res, "stop_reason": "end_turn", "terminal_reason": "completed",
			"session_id": a.sessionID, "total_cost_usd": cost,
			"usage": map[string]any{
				"input_tokens": 2, "cache_creation_input_tokens": 14597,
				"cache_read_input_tokens": 11227, "output_tokens": 4,
			},
			"permission_denials": []any{},
		})
	case "exit":
		os.Exit(s.Code)
	default:
		return fmt.Errorf("unknown op %q", s.Op)
	}
	return nil
}

func compact(raw json.RawMessage) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func writeFile(path string, data []byte) error {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(path, data, 0o644)
}

func gitCommit(msg string) error {
	if err := exec.Command("git", "add", "-A").Run(); err != nil {
		return fmt.Errorf("git add: %w", err)
	}
	out, err := exec.Command("git", "-c", "user.name=fake", "-c", "user.email=fake@example.invalid",
		"-c", "commit.gpgsign=false", "commit", "-m", msg).CombinedOutput()
	if err != nil {
		return fmt.Errorf("git commit: %w: %s", err, out)
	}
	return nil
}
