package adapter

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	adapterIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.[A-Za-z0-9._-]+$`)
	managerIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	appIDRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	errorCodeRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	semverRe    = regexp.MustCompile(`^(0|[1-9][0-9]*)[.](0|[1-9][0-9]*)[.](0|[1-9][0-9]*)(-(0|[1-9][0-9]*|[0-9A-Za-z-]*[A-Za-z-][0-9A-Za-z-]*)([.](0|[1-9][0-9]*|[0-9A-Za-z-]*[A-Za-z-][0-9A-Za-z-]*))*)?([+][0-9A-Za-z-]+([.][0-9A-Za-z-]+)*)?$`)
)

func runeLen(s string) int { return utf8.RuneCountInString(s) }

func validID(s string) bool {
	return len(s) >= 1 && len(s) <= MaxIDLen && !strings.ContainsAny(s, "\r\n\x00")
}

func validAdapterID(s string) bool {
	return len(s) >= 3 && len(s) <= 128 && adapterIDRe.MatchString(s)
}
func validManagerID(s string) bool { return managerIDRe.MatchString(s) }
func validAppID(s string) bool     { return appIDRe.MatchString(s) }
func validVersion(s string) bool   { return semverRe.MatchString(s) }

func validMessage(s string) bool { return runeLen(s) <= MaxMessageLen }

func decodeObject(data []byte, required ...string) (map[string]json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		return nil, protoError("invalid JSON object: %v", err)
	}
	if obj == nil {
		return nil, protoError("expected a JSON object")
	}
	for _, key := range required {
		raw, ok := obj[key]
		if !ok {
			return nil, protoError("missing required field %q", key)
		}
		if strings.TrimSpace(string(raw)) == "null" {
			return nil, protoError("required field %q must not be null", key)
		}
	}
	return obj, nil
}

func decodeArray(data []byte, maxItems int, what string) ([]json.RawMessage, error) {
	if strings.TrimSpace(string(data)) == "null" {
		return nil, protoError("%s must be an array, got null", what)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(data, &items); err != nil {
		return nil, protoError("%s must be an array: %v", what, err)
	}
	if len(items) > maxItems {
		return nil, protoError("%s has %d items, maximum is %d", what, len(items), maxItems)
	}
	return items, nil
}

func validateStrings(raw json.RawMessage, maxItems int, what string) ([]string, error) {
	items, err := decodeArray(raw, maxItems, what)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	for i, item := range items {
		var s string
		if err := json.Unmarshal(item, &s); err != nil {
			return nil, protoError("%s[%d] must be a string", what, i)
		}
		if !validMessage(s) {
			return nil, protoError("%s[%d] exceeds %d characters", what, i, MaxMessageLen)
		}
		out = append(out, s)
	}
	return out, nil
}

func validateNativeReference(raw json.RawMessage, field string) error {
	if len(raw) == 0 {
		return nil
	}
	if len(raw) > MaxNativeReference {
		return protoError("%s exceeds %d bytes", field, MaxNativeReference)
	}
	if !json.Valid(raw) {
		return protoError("%s is not valid JSON", field)
	}
	return nil
}

// ValidateDescriptor validates a describe result and verifies its ID.
func ValidateDescriptor(data []byte, expectedID string) (Descriptor, error) {
	obj, err := decodeObject(data, "protocol", "id", "name", "version", "manager_ids", "capabilities")
	if err != nil {
		return Descriptor{}, err
	}
	var desc Descriptor
	if err := json.Unmarshal(data, &desc); err != nil {
		return Descriptor{}, protoError("invalid descriptor: %v", err)
	}
	if desc.Protocol != ProtocolV1 {
		return Descriptor{}, protoError("unsupported protocol %q (want %q)", desc.Protocol, ProtocolV1)
	}
	if !validAdapterID(desc.ID) {
		return Descriptor{}, protoError("invalid adapter id %q", desc.ID)
	}
	if expectedID != "" && desc.ID != expectedID {
		return Descriptor{}, &Error{
			Code:      CodeConflict,
			AdapterID: expectedID,
			Message:   fmt.Sprintf("adapter described id %q, configured id is %q", desc.ID, expectedID),
		}
	}
	if strings.TrimSpace(desc.Name) == "" || runeLen(desc.Name) > 128 {
		return Descriptor{}, protoError("descriptor name must be 1..128 characters")
	}
	if strings.TrimSpace(desc.Version) == "" || runeLen(desc.Version) > 64 {
		return Descriptor{}, protoError("descriptor version must be 1..64 characters")
	}
	ids, err := decodeArray(obj["manager_ids"], MaxManagerIDs, "manager_ids")
	if err != nil {
		return Descriptor{}, err
	}
	if len(ids) == 0 {
		return Descriptor{}, protoError("manager_ids must contain at least one id")
	}
	managerIDs := make([]string, len(ids))
	for i, raw := range ids {
		if err := json.Unmarshal(raw, &managerIDs[i]); err != nil {
			return Descriptor{}, protoError("manager_ids[%d] must be a string", i)
		}
	}
	desc.ManagerIDs = managerIDs
	seen := map[string]bool{}
	for i, id := range desc.ManagerIDs {
		if !validManagerID(id) {
			return Descriptor{}, protoError("manager_ids[%d] is invalid: %q", i, id)
		}
		if seen[id] {
			return Descriptor{}, protoError("manager_ids contains duplicate %q", id)
		}
		seen[id] = true
	}
	capsObj, err := decodeObject(obj["capabilities"],
		"discover", "plan", "apply", "progress", "status", "cancel", "rollback", "batch", "scoped_update")
	if err != nil {
		return Descriptor{}, protoError("capabilities: %v", err)
	}
	for key := range capsObj {
		var b bool
		if err := json.Unmarshal(capsObj[key], &b); err != nil {
			return Descriptor{}, protoError("capabilities.%s must be a boolean", key)
		}
	}
	if err := json.Unmarshal(obj["capabilities"], &desc.Capabilities); err != nil {
		return Descriptor{}, protoError("invalid capabilities: %v", err)
	}
	return desc, nil
}

func validateCandidate(data []byte, what string) (Candidate, error) {
	obj, err := decodeObject(data, "target_id", "name", "current_version", "available_version", "channel", "manager_id")
	if err != nil {
		return Candidate{}, protoError("%s: %v", what, err)
	}
	var c Candidate
	if err := json.Unmarshal(data, &c); err != nil {
		return Candidate{}, protoError("%s: %v", what, err)
	}
	if !validID(c.TargetID) {
		return Candidate{}, protoError("%s.target_id is invalid", what)
	}
	if strings.TrimSpace(c.Name) == "" || runeLen(c.Name) > 128 {
		return Candidate{}, protoError("%s.name must be 1..128 characters", what)
	}
	if !validVersion(c.CurrentVersion) {
		return Candidate{}, protoError("%s.current_version must be strict SemVer", what)
	}
	if !validVersion(c.AvailableVersion) {
		return Candidate{}, protoError("%s.available_version must be strict SemVer", what)
	}
	if strings.TrimSpace(c.Channel) == "" || runeLen(c.Channel) > 64 {
		return Candidate{}, protoError("%s.channel must be 1..64 characters", what)
	}
	if !validManagerID(c.ManagerID) {
		return Candidate{}, protoError("%s.manager_id is invalid", what)
	}
	if runeLen(c.Summary) > 2048 {
		return Candidate{}, protoError("%s.summary exceeds 2048 characters", what)
	}
	if err := validateNativeReference(c.NativeReference, what+".native_reference"); err != nil {
		return Candidate{}, err
	}
	_ = obj
	return c, nil
}

// ValidateDiscoverOutput validates a discover result data object.
func ValidateDiscoverOutput(data []byte) (DiscoverOutput, error) {
	obj, err := decodeObject(data, "candidates")
	if err != nil {
		return DiscoverOutput{}, err
	}
	items, err := decodeArray(obj["candidates"], MaxCandidates, "candidates")
	if err != nil {
		return DiscoverOutput{}, err
	}
	out := DiscoverOutput{Candidates: make([]Candidate, 0, len(items))}
	for i, item := range items {
		c, err := validateCandidate(item, fmt.Sprintf("candidates[%d]", i))
		if err != nil {
			return DiscoverOutput{}, err
		}
		out.Candidates = append(out.Candidates, c)
	}
	return out, nil
}

// ValidatePlan validates an UpdatePlan object and its nested fields.
func ValidatePlan(data []byte) (Plan, error) {
	obj, err := decodeObject(data,
		"plan_id", "expires_at", "targets", "changes", "download_size", "requires_privilege", "warnings")
	if err != nil {
		return Plan{}, err
	}
	var p Plan
	if err := json.Unmarshal(data, &p); err != nil {
		return Plan{}, protoError("invalid plan: %v", err)
	}
	if !validID(p.PlanID) {
		return Plan{}, protoError("plan_id is invalid")
	}
	if _, err := time.Parse(time.RFC3339Nano, p.ExpiresAt); err != nil {
		if _, err2 := time.Parse(time.RFC3339, p.ExpiresAt); err2 != nil {
			return Plan{}, protoError("expires_at must be RFC 3339")
		}
	}
	targets, err := decodeArray(obj["targets"], MaxTargets, "targets")
	if err != nil {
		return Plan{}, err
	}
	if len(targets) == 0 {
		return Plan{}, protoError("targets must contain at least one target")
	}
	p.Targets = make([]PlanTarget, 0, len(targets))
	for i, raw := range targets {
		tobj, err := decodeObject(raw, "target_id", "package_id", "available_version")
		if err != nil {
			return Plan{}, protoError("targets[%d]: %v", i, err)
		}
		var t PlanTarget
		if err := json.Unmarshal(raw, &t); err != nil {
			return Plan{}, protoError("targets[%d]: %v", i, err)
		}
		if !validID(t.TargetID) {
			return Plan{}, protoError("targets[%d].target_id is invalid", i)
		}
		if strings.TrimSpace(t.PackageID) == "" || runeLen(t.PackageID) > 256 {
			return Plan{}, protoError("targets[%d].package_id must be 1..256 characters", i)
		}
		if t.CurrentVersion != "" && !validVersion(t.CurrentVersion) {
			return Plan{}, protoError("targets[%d].current_version must be strict SemVer", i)
		}
		if !validVersion(t.AvailableVersion) {
			return Plan{}, protoError("targets[%d].available_version must be strict SemVer", i)
		}
		_ = tobj
		p.Targets = append(p.Targets, t)
	}
	changes, err := decodeArray(obj["changes"], MaxChanges, "changes")
	if err != nil {
		return Plan{}, err
	}
	p.Changes = make([]PlanChange, 0, len(changes))
	for i, raw := range changes {
		if _, err := decodeObject(raw, "package_id", "action"); err != nil {
			return Plan{}, protoError("changes[%d]: %v", i, err)
		}
		var c PlanChange
		if err := json.Unmarshal(raw, &c); err != nil {
			return Plan{}, protoError("changes[%d]: %v", i, err)
		}
		if strings.TrimSpace(c.PackageID) == "" || runeLen(c.PackageID) > 256 {
			return Plan{}, protoError("changes[%d].package_id must be 1..256 characters", i)
		}
		switch c.Action {
		case "upgrade", "install", "remove", "downgrade", "replace":
		default:
			return Plan{}, protoError("changes[%d].action is invalid: %q", i, c.Action)
		}
		if c.From != "" && !validVersion(c.From) {
			return Plan{}, protoError("changes[%d].from must be strict SemVer", i)
		}
		if c.To != "" && !validVersion(c.To) {
			return Plan{}, protoError("changes[%d].to must be strict SemVer", i)
		}
		if len(c.RequiredBy) > MaxTargets {
			return Plan{}, protoError("changes[%d].required_by has too many entries", i)
		}
		for j, id := range c.RequiredBy {
			if !validID(id) {
				return Plan{}, protoError("changes[%d].required_by[%d] is invalid", i, j)
			}
		}
		if runeLen(c.Reason) > 2048 {
			return Plan{}, protoError("changes[%d].reason exceeds 2048 characters", i)
		}
		p.Changes = append(p.Changes, c)
	}
	var size int64
	if err := json.Unmarshal(obj["download_size"], &size); err != nil {
		return Plan{}, protoError("download_size must be an integer")
	}
	if size < 0 {
		return Plan{}, protoError("download_size cannot be negative")
	}
	p.DownloadSize = size
	var priv bool
	if err := json.Unmarshal(obj["requires_privilege"], &priv); err != nil {
		return Plan{}, protoError("requires_privilege must be a boolean")
	}
	p.RequiresPrivilege = priv
	warnings, err := validateStrings(obj["warnings"], MaxWarnings, "warnings")
	if err != nil {
		return Plan{}, err
	}
	p.Warnings = warnings
	return p, nil
}

// ValidateApplyResult validates an apply/rollback result data object.
func ValidateApplyResult(data []byte) (ApplyResult, error) {
	obj, err := decodeObject(data, "status", "operation_id", "warnings", "state_modified")
	if err != nil {
		return ApplyResult{}, err
	}
	var r ApplyResult
	if err := json.Unmarshal(data, &r); err != nil {
		return ApplyResult{}, protoError("invalid apply result: %v", err)
	}
	switch r.Status {
	case "updated", "up_to_date":
	default:
		return ApplyResult{}, protoError("apply result status %q is invalid", r.Status)
	}
	if !validID(r.OperationID) {
		return ApplyResult{}, protoError("apply result operation_id is invalid")
	}
	if r.TargetID != "" && !validID(r.TargetID) {
		return ApplyResult{}, protoError("apply result target_id is invalid")
	}
	if r.PackageID != "" && (runeLen(r.PackageID) > 256 || strings.TrimSpace(r.PackageID) == "") {
		return ApplyResult{}, protoError("apply result package_id is invalid")
	}
	if r.PreviousVersion != "" && !validVersion(r.PreviousVersion) {
		return ApplyResult{}, protoError("apply result previous_version must be strict SemVer")
	}
	if r.Version != "" && !validVersion(r.Version) {
		return ApplyResult{}, protoError("apply result version must be strict SemVer")
	}
	switch r.StateModified {
	case "no", "yes", "unknown":
	default:
		return ApplyResult{}, protoError("apply result state_modified %q is invalid", r.StateModified)
	}
	warnings, err := validateStrings(obj["warnings"], MaxWarnings, "warnings")
	if err != nil {
		return ApplyResult{}, err
	}
	r.Warnings = warnings
	return r, nil
}

// ValidateOperationStatus validates a status result data object.
func ValidateOperationStatus(data []byte) (OperationStatus, error) {
	obj, err := decodeObject(data, "operation_id", "status")
	if err != nil {
		return OperationStatus{}, err
	}
	var s OperationStatus
	if err := json.Unmarshal(data, &s); err != nil {
		return OperationStatus{}, protoError("invalid operation status: %v", err)
	}
	if !validID(s.OperationID) {
		return OperationStatus{}, protoError("operation_id is invalid")
	}
	switch s.Status {
	case "running", "succeeded", "failed", "cancelled", "unknown":
	default:
		return OperationStatus{}, protoError("operation status %q is invalid", s.Status)
	}
	if raw, ok := obj["error"]; ok && string(raw) != "null" {
		ae, err := validateAdapterError(raw)
		if err != nil {
			return OperationStatus{}, err
		}
		s.Error = &ae
	}
	return s, nil
}

// ValidateCancelOutput validates a cancel result data object.
func ValidateCancelOutput(data []byte) (CancelOutput, error) {
	obj, err := decodeObject(data, "operation_id", "accepted")
	if err != nil {
		return CancelOutput{}, err
	}
	var c CancelOutput
	if err := json.Unmarshal(data, &c); err != nil {
		return CancelOutput{}, protoError("invalid cancel result: %v", err)
	}
	if !validID(c.OperationID) {
		return CancelOutput{}, protoError("cancel operation_id is invalid")
	}
	var accepted bool
	if err := json.Unmarshal(obj["accepted"], &accepted); err != nil {
		return CancelOutput{}, protoError("cancel accepted must be a boolean")
	}
	c.Accepted = accepted
	return c, nil
}

// ValidateRefreshOutput validates a refresh result data object.
func ValidateRefreshOutput(data []byte) (RefreshResult, error) {
	obj, err := decodeObject(data, "refreshed")
	if err != nil {
		return RefreshResult{}, err
	}
	var r RefreshResult
	if err := json.Unmarshal(data, &r); err != nil {
		return RefreshResult{}, protoError("invalid refresh result: %v", err)
	}
	var refreshed bool
	if err := json.Unmarshal(obj["refreshed"], &refreshed); err != nil {
		return RefreshResult{}, protoError("refresh refreshed must be a boolean")
	}
	r.Refreshed = refreshed
	if raw, ok := obj["warnings"]; ok {
		warnings, err := validateStrings(raw, MaxWarnings, "warnings")
		if err != nil {
			return RefreshResult{}, err
		}
		r.Warnings = warnings
	}
	return r, nil
}

func validateAdapterError(raw json.RawMessage) (AdapterError, error) {
	obj, err := decodeObject(raw, "code", "message")
	if err != nil {
		return AdapterError{}, protoError("error object: %v", err)
	}
	var ae AdapterError
	if err := json.Unmarshal(raw, &ae); err != nil {
		return AdapterError{}, protoError("invalid error object: %v", err)
	}
	if !errorCodeRe.MatchString(ae.Code) {
		return AdapterError{}, protoError("adapter error code is invalid: %q", ae.Code)
	}
	if !validMessage(ae.Message) {
		return AdapterError{}, protoError("adapter error message exceeds %d characters", MaxMessageLen)
	}
	if rawRetry, ok := obj["retryable"]; ok {
		var b bool
		if err := json.Unmarshal(rawRetry, &b); err != nil {
			return AdapterError{}, protoError("error.retryable must be a boolean")
		}
		ae.Retryable = b
	}
	if rawState, ok := obj["state_modified"]; ok {
		var s string
		if err := json.Unmarshal(rawState, &s); err != nil {
			return AdapterError{}, protoError("error.state_modified must be a string")
		}
		switch s {
		case "", "no", "yes", "unknown":
			ae.StateModified = s
		default:
			return AdapterError{}, protoError("error.state_modified %q is invalid", s)
		}
	}
	return ae, nil
}

type parsedEvent struct {
	Kind      string
	RequestID string
	Event     Event
	Data      json.RawMessage
	Error     *AdapterError
}

func parseEventLine(line []byte) (parsedEvent, error) {
	if len(line) == 0 {
		return parsedEvent{}, protoError("empty protocol line")
	}
	if len(line) > MaxLineBytes {
		return parsedEvent{}, protoError("protocol line exceeds %d bytes", MaxLineBytes)
	}
	obj, err := decodeObject(line, "type", "request_id")
	if err != nil {
		return parsedEvent{}, err
	}
	var ev rawEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return parsedEvent{}, protoError("invalid event JSON: %v", err)
	}
	if !validID(ev.RequestID) {
		return parsedEvent{}, protoError("event request_id is invalid")
	}
	out := parsedEvent{RequestID: ev.RequestID}
	switch ev.Type {
	case "progress":
		if _, ok := obj["phase"]; !ok {
			return parsedEvent{}, protoError("progress event missing phase")
		}
		if _, ok := obj["percent"]; !ok || ev.Percent == nil {
			return parsedEvent{}, protoError("progress event missing percent")
		}
		if strings.TrimSpace(ev.Phase) == "" || runeLen(ev.Phase) > 64 {
			return parsedEvent{}, protoError("progress phase must be 1..64 characters")
		}
		if *ev.Percent < 0 || *ev.Percent > 100 {
			return parsedEvent{}, protoError("progress percent must be between 0 and 100")
		}
		out.Kind = "progress"
		out.Event = Event{Type: "progress", Phase: ev.Phase, Percent: *ev.Percent}
	case "log":
		if _, ok := obj["message"]; !ok {
			return parsedEvent{}, protoError("log event missing message")
		}
		switch ev.Level {
		case "debug", "info", "warn", "error":
		default:
			return parsedEvent{}, protoError("log level is invalid: %q", ev.Level)
		}
		if !validMessage(ev.Message) {
			return parsedEvent{}, protoError("log message exceeds %d characters", MaxMessageLen)
		}
		out.Kind = "log"
		out.Event = Event{Type: "log", Level: ev.Level, Message: ev.Message}
	case "warning":
		if _, ok := obj["message"]; !ok {
			return parsedEvent{}, protoError("warning event missing message")
		}
		if !validMessage(ev.Message) {
			return parsedEvent{}, protoError("warning message exceeds %d characters", MaxMessageLen)
		}
		out.Kind = "warning"
		out.Event = Event{Type: "warning", Message: ev.Message}
	case "result":
		rawData, ok := obj["data"]
		if !ok {
			return parsedEvent{}, protoError("result event missing data")
		}
		if _, err := decodeObject(rawData); err != nil {
			return parsedEvent{}, protoError("result event data: %v", err)
		}
		out.Kind = "result"
		out.Data = rawData
	case "error":
		rawErr, ok := obj["error"]
		if !ok {
			return parsedEvent{}, protoError("error event missing error object")
		}
		ae, err := validateAdapterError(rawErr)
		if err != nil {
			return parsedEvent{}, err
		}
		out.Kind = "error"
		out.Error = &ae
	default:
		return parsedEvent{}, protoError("unknown event type %q", ev.Type)
	}
	return out, nil
}

func validateResultData(operation string, data []byte) (any, error) {
	switch operation {
	case OpDescribe:
		return ValidateDescriptor(data, "")
	case OpDiscover:
		return ValidateDiscoverOutput(data)
	case OpPlan:
		return ValidatePlan(data)
	case OpApply, OpRollback:
		return ValidateApplyResult(data)
	case OpStatus:
		return ValidateOperationStatus(data)
	case OpCancel:
		return ValidateCancelOutput(data)
	case OpRefresh:
		return ValidateRefreshOutput(data)
	default:
		return nil, protoError("unknown operation %q", operation)
	}
}
