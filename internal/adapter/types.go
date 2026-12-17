// Package adapter implements the WML Update Adapter Protocol (WUAP v1):
// protocol types, validation, and the controlled exec/NDJSON transport.
package adapter

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	// ProtocolV1 is the only accepted protocol identifier.
	ProtocolV1 = "wml-update-adapter/v1"

	// Protocol limits mirrored by schema/adapter-protocol.schema.json.
	MaxLineBytes          = 1 << 20
	MaxMessageLen         = 4096
	MaxIDLen              = 128
	MaxWarnings           = 64
	MaxTargets            = 64
	MaxManagerIDs         = 64
	MaxArgs               = 64
	MaxArgLen             = 2048
	MaxChanges            = 256
	MaxNativeReference    = 64 << 10
	MaxCandidates         = 64
	MaxAdaptersConfigured = 16
)

// Operation timeouts. Apply uses the configured adapter timeout instead.
const (
	DescribeTimeout     = 15 * time.Second
	MetadataTimeout     = 2 * time.Minute
	ControlTimeout      = 15 * time.Second
	DefaultApplyTimeout = 30 * time.Minute
)

// Stable WML-level adapter error codes.
const (
	CodeUnavailable  = "adapter_unavailable"
	CodeProtocol     = "adapter_protocol"
	CodeTimeout      = "adapter_timeout"
	CodeUnsupported  = "adapter_unsupported"
	CodeConflict     = "adapter_conflict"
	CodeFailed       = "adapter_failed"
	CodePlanExpired  = "plan_expired"
	CodePlanConsumed = "plan_consumed"
	CodePlanInvalid  = "plan_invalid"
)

// Protocol operations.
const (
	OpDescribe = "describe"
	OpDiscover = "discover"
	OpPlan     = "plan"
	OpApply    = "apply"
	OpStatus   = "status"
	OpCancel   = "cancel"
	OpRollback = "rollback"
	OpRefresh  = "refresh"
)

// Error is a typed adapter failure. Code is a stable WML error code.
type Error struct {
	Code          string
	AdapterID     string
	AdapterCode   string
	Message       string
	Retryable     bool
	StateModified string
	Err           error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.Code
}

func (e *Error) Unwrap() error { return e.Err }

func newError(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func protoError(format string, args ...any) *Error {
	return newError(CodeProtocol, format, args...)
}

// Descriptor identifies an adapter and its declared capabilities.
type Descriptor struct {
	Protocol     string       `json:"protocol"`
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	Version      string       `json:"version"`
	ManagerIDs   []string     `json:"manager_ids"`
	Capabilities Capabilities `json:"capabilities"`
}

// Capabilities declares which operations and features the adapter supports.
type Capabilities struct {
	Discover     bool `json:"discover"`
	Plan         bool `json:"plan"`
	Apply        bool `json:"apply"`
	Progress     bool `json:"progress"`
	Status       bool `json:"status"`
	Cancel       bool `json:"cancel"`
	Rollback     bool `json:"rollback"`
	Batch        bool `json:"batch"`
	ScopedUpdate bool `json:"scoped_update"`
}

// DiscoverRequest is the input for the discover operation.
type DiscoverRequest struct {
	AppID          string   `json:"app_id"`
	CurrentVersion string   `json:"current_version"`
	Targets        []string `json:"targets"`
	InstallPath    string   `json:"install_path,omitempty"`
	Channel        string   `json:"channel,omitempty"`
}

// Candidate is one native update candidate returned by discover.
type Candidate struct {
	TargetID         string          `json:"target_id"`
	Name             string          `json:"name"`
	CurrentVersion   string          `json:"current_version"`
	AvailableVersion string          `json:"available_version"`
	Channel          string          `json:"channel"`
	ManagerID        string          `json:"manager_id"`
	Summary          string          `json:"summary,omitempty"`
	NativeReference  json.RawMessage `json:"native_reference,omitempty"`
}

// DiscoverOutput is the result data for discover.
type DiscoverOutput struct {
	Candidates []Candidate `json:"candidates"`
}

// PlanRequest is the input for the plan operation.
type PlanRequest struct {
	TargetID        string          `json:"target_id"`
	CurrentVersion  string          `json:"current_version"`
	Candidate       Candidate       `json:"candidate"`
	NativeReference json.RawMessage `json:"native_reference,omitempty"`
}

// PlanTarget describes one native package targeted by a plan.
type PlanTarget struct {
	TargetID         string `json:"target_id"`
	PackageID        string `json:"package_id"`
	CurrentVersion   string `json:"current_version,omitempty"`
	AvailableVersion string `json:"available_version"`
}

// PlanChange describes one native package change in a plan.
type PlanChange struct {
	PackageID  string   `json:"package_id"`
	Action     string   `json:"action"`
	From       string   `json:"from,omitempty"`
	To         string   `json:"to,omitempty"`
	RequiredBy []string `json:"required_by,omitempty"`
	Reason     string   `json:"reason,omitempty"`
}

// Plan is the concrete native update plan returned by plan and sent back to
// apply verbatim.
type Plan struct {
	PlanID            string       `json:"plan_id"`
	ExpiresAt         string       `json:"expires_at"`
	Targets           []PlanTarget `json:"targets"`
	Changes           []PlanChange `json:"changes"`
	DownloadSize      int64        `json:"download_size"`
	RequiresPrivilege bool         `json:"requires_privilege"`
	Warnings          []string     `json:"warnings"`
}

// Expiry parses ExpiresAt.
func (p *Plan) Expiry() (time.Time, error) {
	if p == nil {
		return time.Time{}, errors.New("nil plan")
	}
	t, err := time.Parse(time.RFC3339Nano, p.ExpiresAt)
	if err != nil {
		t, err = time.Parse(time.RFC3339, p.ExpiresAt)
	}
	return t, err
}

// ApplyInput is sent to the apply operation. PlanRaw preserves the exact plan
// acquired during Check.
type ApplyInput struct {
	OperationID string          `json:"operation_id"`
	Plan        json.RawMessage `json:"plan"`
}

// ApplyResult is the terminal result of apply or rollback.
type ApplyResult struct {
	Status          string   `json:"status"`
	OperationID     string   `json:"operation_id"`
	TargetID        string   `json:"target_id,omitempty"`
	PackageID       string   `json:"package_id,omitempty"`
	PreviousVersion string   `json:"previous_version,omitempty"`
	Version         string   `json:"version,omitempty"`
	Warnings        []string `json:"warnings"`
	StateModified   string   `json:"state_modified"`
}

// OperationStatus is the status operation result.
type OperationStatus struct {
	OperationID string        `json:"operation_id"`
	Status      string        `json:"status"`
	Error       *AdapterError `json:"error,omitempty"`
}

// CancelOutput is the cancel operation result.
type CancelOutput struct {
	OperationID string `json:"operation_id"`
	Accepted    bool   `json:"accepted"`
}

// CancelInput is the cancel operation input.
type CancelInput struct {
	OperationID string `json:"operation_id"`
}

// RollbackRequest is the rollback operation input.
type RollbackRequest struct {
	TargetID         string `json:"target_id,omitempty"`
	PackageID        string `json:"package_id,omitempty"`
	CurrentVersion   string `json:"current_version,omitempty"`
	RequestedVersion string `json:"requested_version,omitempty"`
}

// RefreshResult is the refresh operation result.
type RefreshResult struct {
	Refreshed bool     `json:"refreshed"`
	Warnings  []string `json:"warnings,omitempty"`
}

// AdapterError is an adapter-defined error event payload.
type AdapterError struct {
	Code          string `json:"code"`
	Message       string `json:"message"`
	Retryable     bool   `json:"retryable,omitempty"`
	StateModified string `json:"state_modified,omitempty"`
}

// Event is a validated adapter progress/log/warning event.
type Event struct {
	Type    string
	Phase   string
	Percent float64
	Level   string
	Message string
}

// EventCallback receives adapter events during a request.
type EventCallback func(Event)

type requestEnvelope struct {
	Protocol  string `json:"protocol"`
	RequestID string `json:"request_id"`
	Operation string `json:"operation"`
	Input     any    `json:"input"`
}

type rawEvent struct {
	Type      string          `json:"type"`
	RequestID string          `json:"request_id"`
	Phase     string          `json:"phase"`
	Percent   *float64        `json:"percent"`
	Level     string          `json:"level"`
	Message   string          `json:"message"`
	Data      json.RawMessage `json:"data"`
	Error     *AdapterError   `json:"error"`
}
