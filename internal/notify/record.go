package notify

import (
	"strings"
	"time"
	"unicode/utf8"
)

// headlineMax is the longest headline, in bytes: the format's bound.
const headlineMax = 120

// answerPlace ends the body of a task_blocked. The consumer appends the
// answer to `next` as one more argument, in this place.
const answerPlace = ` "<your answer>"`

// shellPlain is every character an argument may hold to be written as is in
// the body's last line.
const shellPlain = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_@%+=:,./-"

// utc formats a time as the record's text: RFC 3339 with nanoseconds, UTC.
func utc(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// headline makes the headline of a notification: the text cut at its first
// newline, then to headlineMax bytes without splitting a UTF-8 sequence.
func headline(text string) string {
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		text = text[:i]
	}
	if len(text) <= headlineMax {
		return text
	}
	// text[cut] is the byte after the cut: back up while it is inside a rune.
	cut := headlineMax
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

// body is the body of a notification: the run, what happened (second), the
// reason verbatim (omitted when empty) and, last, `next` as a shell command.
// answer appends answerPlace to that last line.
func (n *Notifier) body(second, reason string, next []string, answer bool) string {
	lines := []string{"run " + n.cfg.Run + " of " + n.cfg.Project, second}
	if r := strings.TrimRight(reason, "\n"); r != "" {
		lines = append(lines, r)
	}
	last := shellArgv(next)
	if answer {
		last += answerPlace
	}
	return strings.Join(append(lines, last), "\n")
}

// shellArgv renders an argv for a POSIX shell; the arguments are joined
// with one space.
func shellArgv(argv []string) string {
	out := make([]string, len(argv))
	for i, a := range argv {
		out[i] = shellArg(a)
	}
	return strings.Join(out, " ")
}

// shellArg writes an argument that is not empty and holds only shellPlain
// characters as is; any other is wrapped in single quotes, each `'` inside
// written as a quote, a backslash and a quote.
func shellArg(a string) string {
	plain := a != "" && strings.IndexFunc(a, func(r rune) bool { return !strings.ContainsRune(shellPlain, r) }) < 0
	if plain {
		return a
	}
	return "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
}
