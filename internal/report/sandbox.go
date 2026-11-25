package report

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// SandboxFile is the sandbox record of a run, <state>/runs/<run>/sandbox.json
// (OPERATION_IRONCLAD spec §9). gosplan.db does not hold it.
const SandboxFile = "sandbox.json"

// SandboxSchema is the schema id of SandboxFile.
const SandboxSchema = "gosplan.sandbox/v1"

// Sandbox is the report's view of the run's sandbox record. The credential
// value is never in it, only its source.
type Sandbox struct {
	Mode             string `json:"mode"`
	Net              string `json:"net,omitempty"`
	VerifyNet        string `json:"verify_net,omitempty"`
	Credential       string `json:"credential,omitempty"`
	CredentialSource string `json:"credential_source,omitempty"`
}

// ReadSandbox reads SandboxFile in runDir. A run without the file (one from
// before the sandbox existed) was unsandboxed: mode off.
func ReadSandbox(runDir string) (*Sandbox, error) {
	b, err := os.ReadFile(filepath.Join(runDir, SandboxFile))
	if errors.Is(err, os.ErrNotExist) {
		return &Sandbox{Mode: "off"}, nil
	}
	if err != nil {
		return nil, err
	}
	var s Sandbox
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(runDir, SandboxFile), err)
	}
	if s.Mode == "" {
		return nil, fmt.Errorf("%s: no mode", filepath.Join(runDir, SandboxFile))
	}
	return &s, nil
}

// sandboxLine is the status view's one line about the sandbox.
func sandboxLine(s *Sandbox) string {
	if s.Mode != "on" {
		return "sandbox: " + s.Mode
	}
	cred := s.Credential
	if s.CredentialSource != "" {
		cred = s.CredentialSource
	}
	return fmt.Sprintf("sandbox: on (net %s, verify net %s, credential %s)", s.Net, s.VerifyNet, cred)
}
