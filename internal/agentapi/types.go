// Package agentapi defines the wire contract between the controller and the
// minimal nginx-ui agent. The types here must stay free of controller
// dependencies (database, Gin, nginx business logic) so the agent can import
// them without growing its binary.
package agentapi

import "time"

// APIPrefix is the versioned prefix of the agent runtime API.
const (
	APIPrefix = "/agent/v1"

	PathHealth       = APIPrefix + "/health"
	PathInfo         = APIPrefix + "/info"
	PathStatus       = APIPrefix + "/status"
	PathOperations   = APIPrefix + "/nginx/operations"
	PathNginxTest    = APIPrefix + "/nginx/test"
	PathNginxReload  = APIPrefix + "/nginx/reload"
	PathNginxRestart = APIPrefix + "/nginx/restart"
	PathApply        = APIPrefix + "/apply"
	PathLogs         = APIPrefix + "/logs"
	PathInventory    = APIPrefix + "/inventory"
	PathFilesRead    = APIPrefix + "/files/read"
	PathFilesStat    = APIPrefix + "/files/stat"
	PathFilesList    = APIPrefix + "/files/list"

	// Pairing endpoints intentionally match the full-node wire contract, so the
	// controller's existing relationship code can pair with an agent unchanged.
	PathPairUpgrade          = "/api/node/pair/upgrade"
	PathCredentialRotation   = "/api/node/credentials/%s/rotation"
	PathCredentialRotationOK = "/api/node/credentials/%s/rotation/confirm"
)

// Capabilities reported by an agent. The controller gates pages and routes on
// this list instead of assuming every node implements the full API.
const ()

// AllCapabilities is the static base capability set. The minimal agent has no
// business capabilities of its own: every node feature is provided by a
// module, and the module host capability is appended dynamically when enabled.
func AllCapabilities() []string {
	return nil
}

// Info is returned by GET /agent/v1/info.
type Info struct {
	AgentVersion   string    `json:"agent_version"`
	RuntimeVersion string    `json:"runtime_version"`
	InstanceID     string    `json:"instance_id"`
	Hostname       string    `json:"hostname"`
	GOOS           string    `json:"goos"`
	GOARCH         string    `json:"goarch"`
	Capabilities   []string  `json:"capabilities"`
	Nginx          NginxInfo `json:"nginx"`
	Layout         Layout    `json:"layout"`
}

// NginxInfo describes the nginx installation the agent controls.
type NginxInfo struct {
	SbinPath      string   `json:"sbin_path"`
	ConfigDir     string   `json:"config_dir"`
	ConfigPath    string   `json:"config_path"`
	PIDPath       string   `json:"pid_path"`
	AccessLogPath string   `json:"access_log_path"`
	ErrorLogPath  string   `json:"error_log_path"`
	Version       string   `json:"version,omitempty"`
	Modules       []string `json:"modules,omitempty"`
}

// Layout describes the directory locations the controller uses to build apply
// operations. Sending it from the agent keeps both sides from assuming the
// same distribution layout.
type Layout struct {
	ConfigDir           string   `json:"config_dir"`
	SitesAvailableDir   string   `json:"sites_available_dir"`
	SitesEnabledDir     string   `json:"sites_enabled_dir"`
	StreamsAvailableDir string   `json:"streams_available_dir"`
	StreamsEnabledDir   string   `json:"streams_enabled_dir"`
	CertDirs            []string `json:"cert_dirs"`
	LogDirs             []string `json:"log_dirs"`
	MaintenanceDir      string   `json:"maintenance_dir"`
}

// Status is returned by GET /agent/v1/status.
type Status struct {
	Nginx     NginxStatus  `json:"nginx"`
	System    SystemStatus `json:"system"`
	LastApply *ApplyRecord `json:"last_apply,omitempty"`
}

// NginxStatus is the runtime view of the nginx process.
type NginxStatus struct {
	Running       bool   `json:"running"`
	PID           int    `json:"pid,omitempty"`
	Version       string `json:"version,omitempty"`
	UptimeSeconds int64  `json:"uptime_seconds,omitempty"`
}

// SystemStatus carries the host metrics the dashboard needs. The shape mirrors
// the controller's analytic payload closely enough that the frontend does not
// need a second renderer.
type SystemStatus struct {
	CPUPercent    float64 `json:"cpu_percent"`
	MemoryPercent float64 `json:"memory_percent"`
	DiskPercent   float64 `json:"disk_percent"`
	Load1         float64 `json:"load1"`
	Load5         float64 `json:"load5"`
	Load15        float64 `json:"load15"`
	Uptime        uint64  `json:"uptime"`
	CPUNum        int     `json:"cpu_num"`
	MemoryTotal   string  `json:"memory_total"`
	DiskTotal     string  `json:"disk_total"`
}

// ControlResult is the result of one nginx control command.
type ControlResult struct {
	OK       bool   `json:"ok"`
	Output   string `json:"output,omitempty"`
	ExitCode int    `json:"exit_code,omitempty"`
	Level    string `json:"level,omitempty"`
}

// Operation is the asynchronous state of a restart.
type Operation struct {
	ID         string     `json:"id"`
	Action     string     `json:"action"`
	State      string     `json:"state"`
	Message    string     `json:"message,omitempty"`
	ExitCode   *int       `json:"exit_code,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// ApplyRequest is the body of POST /agent/v1/apply.
type ApplyRequest struct {
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
	Reason         string            `json:"reason,omitempty"`
	Ops            []FileOp          `json:"ops"`
	Nginx          NginxApplyOptions `json:"nginx"`
}

// NginxApplyOptions selects what the agent does after writing the files.
type NginxApplyOptions struct {
	Test   bool `json:"test"`
	Reload bool `json:"reload"`
}

// ApplyResult is the response of POST /agent/v1/apply.
type ApplyResult struct {
	Applied    []AppliedOp    `json:"applied"`
	Skipped    []SkippedOp    `json:"skipped"`
	RolledBack bool           `json:"rolled_back"`
	Degraded   bool           `json:"degraded"`
	State      string         `json:"state"`
	Test       *ControlResult `json:"test,omitempty"`
	Reload     *ControlResult `json:"reload,omitempty"`
}

// Apply states.
const (
	ApplyStateApplied    = "applied"
	ApplyStateNoop       = "noop"
	ApplyStateRolledBack = "rolled_back"
	ApplyStateDegraded   = "degraded"
	ApplyStateFailed     = "failed"
)

// AppliedOp reports one operation that changed the file system.
type AppliedOp struct {
	Type   string `json:"type"`
	Path   string `json:"path"`
	Size   int64  `json:"size,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

// SkippedOp reports one write that was already in the desired state.
type SkippedOp struct {
	Type string `json:"type"`
	Path string `json:"path"`
}

// ApplyRecord is a compact journal entry kept by the agent for drift checks.
type ApplyRecord struct {
	At             time.Time   `json:"at"`
	Reason         string      `json:"reason,omitempty"`
	IdempotencyKey string      `json:"idempotency_key,omitempty"`
	State          string      `json:"state"`
	Files          []FileState `json:"files,omitempty"`
}

// FileState is the last written hash of a managed file.
type FileState struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size,omitempty"`
}

// Journal is returned by GET /agent/v1/journal.
type Journal struct {
	Entries []ApplyRecord `json:"entries"`
}

// FileEntry is one entry of a directory listing.
type FileEntry struct {
	Name          string    `json:"name"`
	Path          string    `json:"path"`
	IsDir         bool      `json:"is_dir"`
	Size          int64     `json:"size"`
	Mode          string    `json:"mode"`
	ModTime       time.Time `json:"mod_time"`
	LinkTarget    string    `json:"link_target,omitempty"`
	SHA256        string    `json:"sha256,omitempty"`
	Managed       bool      `json:"managed"`
	AppliedSHA256 string    `json:"applied_sha256,omitempty"`
	Drifted       bool      `json:"drifted"`
}

// FilePayload is returned for a single file read.
type FilePayload struct {
	Path     string `json:"path"`
	Content  string `json:"content"`
	Encoding string `json:"encoding"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
	Mode     string `json:"mode"`
}

// LogPage is returned by GET /agent/v1/logs.
type LogPage struct {
	Path    string   `json:"path"`
	Lines   []string `json:"lines"`
	Offset  int64    `json:"offset"`
	Size    int64    `json:"size"`
	HasMore bool     `json:"has_more"`
}

// PairRequest mirrors the controller's legacy pairing payload.
type PairRequest struct {
	ControllerInstanceID string `json:"controller_instance_id"`
	PublicKey            string `json:"public_key"`
}

// PairResponse mirrors the target answer the controller verifies.
type PairResponse struct {
	CredentialID     string `json:"credential_id"`
	TargetInstanceID string `json:"target_instance_id"`
	Confirmation     string `json:"confirmation"`
}

// RotationRequest is the body of the two-phase credential rotation endpoints.
type RotationRequest struct {
	PublicKey string `json:"public_key"`
}

// Health is the unauthenticated liveness response.
type Health struct {
	Status  string `json:"status"`
	Version string `json:"version"`
}

// InventoryEntry describes one configuration file found on this shell.
type InventoryEntry struct {
	Name          string    `json:"name"`
	Path          string    `json:"path"`
	Kind          string    `json:"kind"`
	Enabled       bool      `json:"enabled"`
	Size          int64     `json:"size"`
	Mode          string    `json:"mode"`
	ModTime       time.Time `json:"mod_time"`
	LinkTarget    string    `json:"link_target,omitempty"`
	SHA256        string    `json:"sha256,omitempty"`
	Managed       bool      `json:"managed"`
	AppliedSHA256 string    `json:"applied_sha256,omitempty"`
	Drifted       bool      `json:"drifted"`
}

// Inventory is the local file inventory returned by the shell.
type Inventory struct {
	Entries []InventoryEntry `json:"entries"`
}
