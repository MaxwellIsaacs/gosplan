package events

// Payload types for each event Type. Field names and meanings match
// ~/specs/nightrunner-go/m1/00-event-schema.md; JSON tags are the wire format.

type RunStartedData struct {
	Spec           string `json:"spec"`
	Project        string `json:"project"`
	ConfigSHA256   string `json:"config_sha256"`
	GosplanVersion string `json:"gosplan_version"`
}

type TaskStateData struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Reason string `json:"reason,omitempty"`
}

type LaunchData struct {
	Attempt    int    `json:"attempt"`
	Model      string `json:"model"`
	SessionID  string `json:"session_id"`
	BaseSHA    string `json:"base_sha"`
	Branch     string `json:"branch"`
	ArgvSHA256 string `json:"argv_sha256"`
}

type Usage struct {
	Input       int64 `json:"input"`
	Output      int64 `json:"output"`
	CacheRead   int64 `json:"cache_read"`
	CacheCreate int64 `json:"cache_create"`
}

type AttemptResultData struct {
	Attempt    int     `json:"attempt"`
	ExitCode   int     `json:"exit_code"`
	Subtype    string  `json:"subtype"`
	IsError    bool    `json:"is_error"`
	NumTurns   int     `json:"num_turns"`
	DurationMS int64   `json:"duration_ms"`
	CostUSD    float64 `json:"cost_usd"`
	Usage      Usage   `json:"usage"`
}

type GateStatus string

const (
	GatePass GateStatus = "pass"
	GateFail GateStatus = "fail"
	GateSkip GateStatus = "skip"
)

type GateData struct {
	Name       string     `json:"name"`
	Status     GateStatus `json:"status"`
	Detail     string     `json:"detail,omitempty"`
	DurationMS int64      `json:"duration_ms"`
}

type CommandResult struct {
	Name       string   `json:"name"`
	Argv       []string `json:"argv"`
	ExitCode   int      `json:"exit_code"`
	DurationMS int64    `json:"duration_ms"`
}

type VerdictData struct {
	TreeSHA     string          `json:"tree_sha"`
	CacheHit    bool            `json:"cache_hit"`
	Commands    []CommandResult `json:"commands"`
	Result      string          `json:"result"` // "pass" | "fail"
	FailedGates []string        `json:"failed_gates"`
}

type BlockerData struct {
	Reason     string `json:"reason"`
	QuestionID string `json:"question_id"`
}

type RunFinishedData struct {
	Status string `json:"status"` // complete | halted | aborted
	Reason string `json:"reason,omitempty"`
}

// Park kinds (ParkData.Kind) and states (ParkData.State).
const (
	ParkDisk           = "disk"           // free space under the soft floor
	ParkMemory         = "memory"         // memory admission is refusing a start
	ParkCredential     = "credential"     // no worker credential with enough life
	ParkInfrastructure = "infrastructure" // backing off after failed launches
	ParkVerifier       = "verifier"       // backing off after could-not-verify results
	ParkUsageLimit     = "usage_limit"    // the usage window is exhausted
	ParkAnswer         = "answer"         // a blocked task waits for the operator's answer

	ParkBegin = "begin"
	ParkEnd   = "end"
)

// ParkData records that the run (envelope task "") or one task (envelope
// task = its id) stopped starting work and waits, and later that the wait
// ended. One "begin" per park, written when it starts, not on every
// recheck; one "end" when it clears or is given up. A park still open when
// the run halts or its orchestrator dies has no "end". A park never changes
// a task's status and never charges an attempt.
type ParkData struct {
	Kind   string `json:"kind"`
	State  string `json:"state"`
	Reason string `json:"reason"`
	// Until is when the park ends by itself or is given up (RFC 3339 UTC);
	// "" when that is not known.
	Until string `json:"until,omitempty"`
	// RecheckSeconds is how often the condition is looked at again; 0 when
	// the park only waits for Until.
	RecheckSeconds float64 `json:"recheck_seconds,omitempty"`
	// Rule, for an answer park, names the answer-wait rule that set Until:
	// "task", "kind:<block kind>", "run" or "default".
	Rule string `json:"rule,omitempty"`
}

// AnswerData records an operator answer applied to a blocked task of a live
// run (envelope task = the task). ID is the inbox file's name without
// ".json"; SHA256 is of that file's bytes.
type AnswerData struct {
	ID     string `json:"id"`
	SHA256 string `json:"sha256"`
	Forced bool   `json:"forced,omitempty"`
}
