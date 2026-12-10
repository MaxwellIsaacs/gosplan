package notify

import (
	"bytes"
	"os/exec"
	"syscall"
	"time"
)

// deliverQueue hands the queued lines to the notify command, one at a time
// and in order, until the queue is empty.
func (n *Notifier) deliverQueue() {
	defer n.recoverTo("notify command")
	defer n.deliverWG.Done()
	for {
		n.deliverMu.Lock()
		if len(n.queue) == 0 {
			n.delivering = false
			n.deliverMu.Unlock()
			return
		}
		d := n.queue[0]
		n.queue = n.queue[1:]
		n.deliverMu.Unlock()
		n.deliver(d)
	}
}

// deliver starts the notify command once, for one line: argv [PROG, headline,
// body] with no shell, the line on stdin, the orchestrator's environment,
// its output discarded. It is stopped, with any process it left in its
// process group, after the timeout. Whatever went wrong is one stderr line;
// the run, its exit code and notify.jsonl are not touched.
func (n *Notifier) deliver(d delivery) {
	prog := n.cfg.NotifyCmd
	cmd := exec.Command(prog, d.headline, d.body)
	cmd.Stdin = bytes.NewReader(d.line)
	// Its own process group, so that a child it left is killed with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Real time, whatever clock the notifier is tested with: a command runs in it.
	started := time.Now()
	if err := cmd.Start(); err != nil {
		n.warn("%s: %v", prog, err)
		return
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	var kill *time.Timer
	if n.cfg.NotifyTimeout > 0 {
		kill = time.AfterFunc(n.cfg.NotifyTimeout, func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	}
	err := <-waited
	if kill != nil {
		kill.Stop()
	}
	if kill != nil && time.Since(started) >= n.cfg.NotifyTimeout {
		// The group was killed and Wait has returned.
		n.warn("%s: stopped after %s (--notify-timeout)", prog, n.cfg.NotifyTimeout)
		return
	}
	if err != nil {
		n.warn("%s: %v", prog, err)
	}
}
