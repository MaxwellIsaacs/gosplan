package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/MaxwellIsaacs/gosplan/internal/report"
)

// sandboxRecord is <run dir>/sandbox.json (spec §9). It names sources and
// settings, never a secret value.
type sandboxRecord struct {
	Schema           string   `json:"schema"`
	Mode             string   `json:"mode"`
	Net              string   `json:"net"`
	VerifyNet        string   `json:"verify_net"`
	Credential       string   `json:"credential"`
	CredentialSource string   `json:"credential_source"`
	Bwrap            string   `json:"bwrap"`
	RO               []string `json:"ro"`
	RW               []string `json:"rw"`
	Env              []string `json:"env"`
	NetDeny          []string `json:"net_deny"`
	MemoryMax        string   `json:"memory_max"`
	TasksMax         string   `json:"tasks_max"`
	// VerifySockets are the --sandbox-verify-socket paths, VerifyEnv the
	// --sandbox-verify-env names (never a value).
	VerifySockets []string `json:"verify_sockets"`
	VerifyEnv     []string `json:"verify_env"`
}

// offRecord is the record of an unsandboxed run.
type offRecord struct {
	Schema string `json:"schema"`
	Mode   string `json:"mode"`
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// newSandboxRecord is the record of this invocation.
func newSandboxRecord(opt Options) sandboxRecord {
	r := sandboxRecord{Schema: report.SandboxSchema, Mode: opt.sandboxMode()}
	if r.Mode != SandboxOn {
		return r
	}
	s := opt.SandboxOpts
	r.Credential = s.Credential
	r.RO, r.RW, r.Env, r.NetDeny = nonNilStrings(s.RO), nonNilStrings(s.RW), nonNilStrings(s.Env), nonNilStrings(s.NetDeny)
	r.MemoryMax, r.TasksMax = s.MemoryMax, s.TasksMax
	r.VerifySockets, r.VerifyEnv = nonNilStrings(s.VerifySockets), nonNilStrings(s.VerifyEnv)
	if sb := opt.sb; sb != nil {
		r.Net, r.VerifyNet, r.CredentialSource, r.Bwrap = sb.net, sb.verifyNet, sb.credSource, sb.bwrap
	}
	return r
}

// writeSandboxRecord writes the record to runDir atomically, 0600.
func writeSandboxRecord(runDir string, r sandboxRecord) error {
	var v any = r
	if r.Mode != SandboxOn {
		v = offRecord{Schema: r.Schema, Mode: r.Mode}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(runDir, ".sandbox-*.tmp") // 0600
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, filepath.Join(runDir, report.SandboxFile)); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// readSandboxMode is the mode a run was started with; a run directory
// without the record (a run from before the sandbox) is off.
func readSandboxMode(runDir string) (string, error) {
	s, err := report.ReadSandbox(runDir)
	if err != nil {
		return "", err
	}
	return s.Mode, nil
}

// sourceRecorder rewrites the record when a launch uses another credential
// source than the one recorded (spec §9).
type sourceRecorder struct {
	mu     sync.Mutex
	runDir string
	rec    sandboxRecord
}

func (s *sourceRecorder) record(source string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if source == s.rec.CredentialSource {
		return nil
	}
	s.rec.CredentialSource = source
	return writeSandboxRecord(s.runDir, s.rec)
}

// fillSandbox sets rep.Sandbox from the run directory's record.
func fillSandbox(rep *report.Report, runDir string) error {
	s, err := report.ReadSandbox(runDir)
	if err != nil {
		return err
	}
	rep.Sandbox = s
	return nil
}
