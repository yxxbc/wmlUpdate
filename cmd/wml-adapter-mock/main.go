// Command wml-adapter-mock is a stdlib-only implementation of the
// wml-update-adapter/v1 sidecar protocol for conformance testing.
//
// It reads one JSON request per stdin line, writes NDJSON events to stdout and
// keeps stderr free of protocol traffic. Behaviour is driven by a shared JSON
// scenario file (--scenario PATH or WML_ADAPTER_SCENARIO).
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"sync"
	"time"
)

const protocolV1 = "wml-update-adapter/v1"

type opBehavior struct {
	DelayMS            *int              `json:"delay_ms,omitempty"`
	Hang               bool              `json:"hang,omitempty"`
	Error              json.RawMessage   `json:"error,omitempty"`
	InvalidJSON        bool              `json:"invalid_json,omitempty"`
	ExitCode           *int              `json:"exit_code,omitempty"`
	ExtraTerminal      bool              `json:"extra_terminal,omitempty"`
	AfterTerminal      []json.RawMessage `json:"after_terminal,omitempty"`
	OversizedLineBytes int               `json:"oversized_line_bytes,omitempty"`
	Events             []json.RawMessage `json:"events,omitempty"`
}

type discoverConfig struct {
	opBehavior
	Candidates json.RawMessage `json:"candidates,omitempty"`
}

type planConfig struct {
	opBehavior
	Template          json.RawMessage `json:"template,omitempty"`
	PlanID            *string         `json:"plan_id,omitempty"`
	ExpiresAt         *string         `json:"expires_at,omitempty"`
	ExpiresInMS       *int64          `json:"expires_in_ms,omitempty"`
	Targets           json.RawMessage `json:"targets,omitempty"`
	Changes           json.RawMessage `json:"changes,omitempty"`
	DownloadSize      *int64          `json:"download_size,omitempty"`
	RequiresPrivilege *bool           `json:"requires_privilege,omitempty"`
	Warnings          json.RawMessage `json:"warnings,omitempty"`
}

type applyConfig struct {
	opBehavior
	Status          string            `json:"status,omitempty"`
	Result          json.RawMessage   `json:"result,omitempty"`
	Warnings        json.RawMessage   `json:"warnings,omitempty"`
	StateModified   string            `json:"state_modified,omitempty"`
	IgnoreCancel    bool              `json:"ignore_cancel,omitempty"`
	ProgressSteps   []json.RawMessage `json:"progress_steps,omitempty"`
	ProgressDelayMS *int              `json:"progress_delay_ms,omitempty"`
}

type statusConfig struct {
	opBehavior
	Result json.RawMessage `json:"result,omitempty"`
}

type cancelConfig struct {
	opBehavior
	Accepted *bool `json:"accepted,omitempty"`
}

type rollbackConfig struct {
	opBehavior
	Result json.RawMessage `json:"result,omitempty"`
}

type refreshConfig struct {
	opBehavior
	Result json.RawMessage `json:"result,omitempty"`
}

type scenarioConfig struct {
	SchemaVersion int             `json:"schema_version"`
	Descriptor    json.RawMessage `json:"descriptor,omitempty"`
	Describe      *opBehavior     `json:"describe,omitempty"`
	Discover      discoverConfig  `json:"discover,omitempty"`
	Plan          planConfig      `json:"plan,omitempty"`
	Apply         applyConfig     `json:"apply,omitempty"`
	Status        statusConfig    `json:"status,omitempty"`
	Cancel        cancelConfig    `json:"cancel,omitempty"`
	Rollback      rollbackConfig  `json:"rollback,omitempty"`
	Refresh       refreshConfig   `json:"refresh,omitempty"`
	RecordPath    string          `json:"record_path,omitempty"`
}

type request struct {
	Protocol  string          `json:"protocol"`
	RequestID string          `json:"request_id"`
	Operation string          `json:"operation"`
	Input     json.RawMessage `json:"input"`
}

type storedPlan struct {
	raw       json.RawMessage
	value     any
	expiresAt time.Time
	candidate map[string]any
}

type operationState struct {
	id           string
	status       string
	errObj       json.RawMessage
	cancelCh     chan struct{}
	cancelOnce   sync.Once
	ignoreCancel bool
}

func (o *operationState) requestCancel() {
	o.cancelOnce.Do(func() { close(o.cancelCh) })
}

type mockServer struct {
	scenario scenarioConfig
	now      func() time.Time
	wg       sync.WaitGroup

	outMu sync.Mutex
	out   *bufio.Writer

	recordMu sync.Mutex
	record   *os.File

	stateMu       sync.Mutex
	descriptor    map[string]any
	capabilities  map[string]bool
	plans         map[string]*storedPlan
	ops           map[string]*operationState
	planSeq       int64
	rollbackSeq   int64
	lastCandidate map[string]any
}

func defaultDescriptor() map[string]any {
	return map[string]any{
		"protocol":    protocolV1,
		"id":          "org.example.mock",
		"name":        "WML Mock Adapter",
		"version":     "1.0.0",
		"manager_ids": []any{"mock.manager"},
		"capabilities": map[string]any{
			"discover":      true,
			"plan":          true,
			"apply":         true,
			"progress":      true,
			"status":        true,
			"cancel":        true,
			"rollback":      false,
			"batch":         false,
			"scoped_update": true,
		},
	}
}

func defaultCandidate() map[string]any {
	return map[string]any{
		"target_id":         "com.example.app",
		"name":              "Example App",
		"current_version":   "1.0.0",
		"available_version": "2.0.0",
		"channel":           "stable",
		"manager_id":        "mock.manager",
		"summary":           "Mock update",
	}
}

func newMockServer(sc scenarioConfig, recordPath string) (*mockServer, error) {
	s := &mockServer{
		scenario:     sc,
		now:          time.Now,
		out:          bufio.NewWriter(os.Stdout),
		plans:        make(map[string]*storedPlan),
		ops:          make(map[string]*operationState),
		capabilities: map[string]bool{},
	}
	desc := defaultDescriptor()
	if len(sc.Descriptor) > 0 && string(sc.Descriptor) != "null" {
		var parsed map[string]any
		if err := json.Unmarshal(sc.Descriptor, &parsed); err != nil {
			return nil, fmt.Errorf("descriptor: %w", err)
		}
		desc = parsed
	}
	s.descriptor = desc
	if caps, ok := desc["capabilities"].(map[string]any); ok {
		for k, v := range caps {
			if b, ok := v.(bool); ok {
				s.capabilities[k] = b
			}
		}
	}
	if recordPath != "" {
		f, err := os.OpenFile(recordPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, fmt.Errorf("open record_path: %w", err)
		}
		s.record = f
	}
	return s, nil
}

func (s *mockServer) close() {
	s.outMu.Lock()
	_ = s.out.Flush()
	s.outMu.Unlock()
	if s.record != nil {
		_ = s.record.Close()
	}
}

func (s *mockServer) writeRawLocked(raw string) {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	_, _ = s.out.WriteString(raw)
	if !strings.HasSuffix(raw, "\n") {
		_ = s.out.WriteByte('\n')
	}
	_ = s.out.Flush()
}

func (s *mockServer) writeValue(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.writeRawLocked(string(data))
}

func (s *mockServer) flushOutput() {
	s.outMu.Lock()
	_ = s.out.Flush()
	s.outMu.Unlock()
}

func (s *mockServer) recordLine(v any) {
	if s.record == nil {
		return
	}
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.recordMu.Lock()
	_, _ = s.record.Write(append(data, '\n'))
	s.recordMu.Unlock()
}

func (s *mockServer) recordRequest(req request) {
	s.recordLine(map[string]any{
		"event":      "request",
		"time":       s.now().UTC().Format(time.RFC3339Nano),
		"request_id": req.RequestID,
		"operation":  req.Operation,
		"input":      rawOrNil(req.Input),
	})
}

func (s *mockServer) recordTerminal(req request, eventType string, errObj any) {
	entry := map[string]any{
		"event":      "terminal",
		"time":       s.now().UTC().Format(time.RFC3339Nano),
		"request_id": req.RequestID,
		"operation":  req.Operation,
		"type":       eventType,
	}
	if errObj != nil {
		entry["error"] = errObj
	}
	s.recordLine(entry)
}

func rawOrNil(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	return v
}

func hasRaw(raw json.RawMessage) bool {
	return len(raw) > 0 && strings.TrimSpace(string(raw)) != "null" && strings.TrimSpace(string(raw)) != ""
}

func (s *mockServer) emitEvent(req request, raw json.RawMessage, defaultType string) {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return
	}
	if _, ok := obj["type"]; !ok && defaultType != "" {
		obj["type"] = defaultType
	}
	obj["request_id"] = req.RequestID
	s.writeValue(obj)
}

func (s *mockServer) emitBehaviorEvents(req request, b *opBehavior, extra []json.RawMessage) {
	for _, ev := range extra {
		s.emitEvent(req, ev, "progress")
	}
	for _, ev := range b.Events {
		s.emitEvent(req, ev, "")
	}
}

func (s *mockServer) emitError(req request, op string, errObj map[string]any) {
	if errObj == nil {
		errObj = map[string]any{}
	}
	if _, ok := errObj["code"]; !ok {
		errObj["code"] = "mock_error"
	}
	if _, ok := errObj["message"]; !ok {
		errObj["message"] = "mock adapter error"
	}
	if _, ok := errObj["retryable"]; !ok {
		errObj["retryable"] = false
	}
	if _, ok := errObj["state_modified"]; !ok {
		errObj["state_modified"] = "no"
	}
	s.writeValue(map[string]any{
		"type":       "error",
		"request_id": req.RequestID,
		"error":      errObj,
	})
	s.recordTerminal(req, "error", errObj)
}

func (s *mockServer) emitConfiguredError(req request, b *opBehavior) bool {
	if !hasRaw(b.Error) {
		return false
	}
	var errObj map[string]any
	if err := json.Unmarshal(b.Error, &errObj); err != nil {
		errObj = map[string]any{"code": "mock_error", "message": string(b.Error)}
	}
	s.emitError(req, req.Operation, errObj)
	return true
}

func (s *mockServer) emitResult(req request, op string, data any) {
	s.writeValue(map[string]any{
		"type":       "result",
		"request_id": req.RequestID,
		"data":       data,
	})
	s.recordTerminal(req, "result", nil)
}

func (s *mockServer) finishSpecial(req request, b *opBehavior) bool {
	if b.OversizedLineBytes > 0 {
		size := b.OversizedLineBytes
		prefix := fmt.Sprintf(`{"type":"log","request_id":%q,"level":"info","message":"`, req.RequestID)
		suffix := `"}`
		padding := size - len(prefix) - len(suffix)
		if padding < 0 {
			padding = 0
		}
		s.writeRawLocked(prefix + strings.Repeat("x", padding) + suffix)
		return true
	}
	if b.InvalidJSON {
		s.writeRawLocked(`{"type":"result","request_id":`)
		return true
	}
	if b.ExitCode != nil {
		s.flushOutput()
		if s.record != nil {
			_ = s.record.Sync()
		}
		os.Exit(*b.ExitCode)
	}
	return false
}

func (s *mockServer) writeAfterTerminal(req request, b *opBehavior) {
	if b.ExtraTerminal {
		s.writeValue(map[string]any{
			"type":       "result",
			"request_id": req.RequestID,
			"data":       map[string]any{},
		})
	}
	for _, raw := range b.AfterTerminal {
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			continue
		}
		if _, ok := obj["request_id"]; !ok {
			obj["request_id"] = req.RequestID
		}
		s.writeValue(obj)
	}
}

func sleepInterruptible(ms int, cancelCh <-chan struct{}, ignoreCancel bool) (cancelled bool) {
	if ms <= 0 {
		return false
	}
	if ignoreCancel || cancelCh == nil {
		time.Sleep(time.Duration(ms) * time.Millisecond)
		return false
	}
	timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
		return false
	case <-cancelCh:
		return true
	}
}

func (s *mockServer) waitBehavior(b *opBehavior, cancelCh <-chan struct{}, ignoreCancel bool) (cancelled bool) {
	delay := 0
	if b.DelayMS != nil {
		delay = *b.DelayMS
	}
	if delay > 0 {
		if sleepInterruptible(delay, cancelCh, ignoreCancel) {
			return true
		}
	}
	if b.Hang {
		if cancelCh == nil || ignoreCancel {
			select {}
		}
		<-cancelCh
		return true
	}
	if cancelCh != nil && !ignoreCancel {
		select {
		case <-cancelCh:
			return true
		default:
		}
	}
	return false
}

func (s *mockServer) handleDescribe(req request) {
	b := s.scenario.Describe
	if b == nil {
		b = &opBehavior{}
	}
	s.emitBehaviorEvents(req, b, nil)
	if s.waitBehavior(b, nil, false) {
		return
	}
	if s.finishSpecial(req, b) {
		return
	}
	if s.emitConfiguredError(req, b) {
		return
	}
	s.stateMu.Lock()
	desc := s.descriptor
	s.stateMu.Unlock()
	s.emitResult(req, "describe", desc)
	s.writeAfterTerminal(req, b)
}

func firstCandidate(raw json.RawMessage) map[string]any {
	if !hasRaw(raw) {
		return nil
	}
	var list []any
	if err := json.Unmarshal(raw, &list); err != nil || len(list) == 0 {
		return nil
	}
	m, _ := list[0].(map[string]any)
	return m
}

func (s *mockServer) handleDiscover(req request) {
	b := &s.scenario.Discover.opBehavior
	s.emitBehaviorEvents(req, b, nil)
	if s.waitBehavior(b, nil, false) {
		return
	}
	if s.finishSpecial(req, b) {
		return
	}
	if s.emitConfiguredError(req, b) {
		return
	}
	var data any
	if hasRaw(s.scenario.Discover.Candidates) {
		var list any
		if err := json.Unmarshal(s.scenario.Discover.Candidates, &list); err != nil {
			list = []any{}
		}
		data = map[string]any{"candidates": list}
		if flat, ok := list.([]any); ok {
			for _, item := range flat {
				if cand, ok := item.(map[string]any); ok {
					s.stateMu.Lock()
					s.lastCandidate = cand
					s.stateMu.Unlock()
					break
				}
			}
		}
	} else {
		cand := defaultCandidate()
		data = map[string]any{"candidates": []any{cand}}
		s.stateMu.Lock()
		s.lastCandidate = cand
		s.stateMu.Unlock()
	}
	s.emitResult(req, "discover", data)
	s.writeAfterTerminal(req, b)
}

func stringField(m map[string]any, key, fallback string) string {
	if m == nil {
		return fallback
	}
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return fallback
}

func substitute(v any, values map[string]string) any {
	switch x := v.(type) {
	case string:
		for k, val := range values {
			x = strings.ReplaceAll(x, "{{"+k+"}}", val)
		}
		return x
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = substitute(x[i], values)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = substitute(val, values)
		}
		return out
	default:
		return v
	}
}

func (s *mockServer) candidateFromPlanInput(input json.RawMessage) map[string]any {
	var in map[string]any
	_ = json.Unmarshal(input, &in)
	if cand, ok := in["candidate"].(map[string]any); ok && cand != nil {
		return cand
	}
	s.stateMu.Lock()
	cand := s.lastCandidate
	s.stateMu.Unlock()
	if cand == nil {
		return defaultCandidate()
	}
	return cand
}

func (s *mockServer) handlePlan(req request) {
	b := &s.scenario.Plan.opBehavior
	s.emitBehaviorEvents(req, b, nil)
	if s.waitBehavior(b, nil, false) {
		return
	}
	if s.finishSpecial(req, b) {
		return
	}
	if s.emitConfiguredError(req, b) {
		return
	}
	cand := s.candidateFromPlanInput(req.Input)
	targetID := stringField(cand, "target_id", "com.example.app")
	packageID := stringField(cand, "package_id", targetID)
	current := stringField(cand, "current_version", "1.0.0")
	available := stringField(cand, "available_version", "2.0.0")
	channel := stringField(cand, "channel", "stable")
	managerID := stringField(cand, "manager_id", "mock.manager")

	planCfg := s.scenario.Plan
	var planMap map[string]any
	if hasRaw(planCfg.Template) {
		var tmpl any
		if err := json.Unmarshal(planCfg.Template, &tmpl); err != nil {
			tmpl = map[string]any{}
		}
		if m, ok := tmpl.(map[string]any); ok {
			planMap = m
		} else {
			planMap = map[string]any{}
		}
	} else {
		planMap = map[string]any{
			"targets": []any{
				map[string]any{
					"target_id":         targetID,
					"package_id":        packageID,
					"current_version":   current,
					"available_version": available,
				},
			},
			"changes": []any{
				map[string]any{
					"package_id": packageID,
					"action":     "upgrade",
					"from":       current,
					"to":         available,
				},
			},
			"download_size":      int64(0),
			"requires_privilege": false,
			"warnings":           []any{},
		}
	}
	if hasRaw(planCfg.Targets) {
		planMap["targets"] = rawOrNil(planCfg.Targets)
	}
	if hasRaw(planCfg.Changes) {
		planMap["changes"] = rawOrNil(planCfg.Changes)
	}
	if planCfg.DownloadSize != nil {
		planMap["download_size"] = *planCfg.DownloadSize
	}
	if planCfg.RequiresPrivilege != nil {
		planMap["requires_privilege"] = *planCfg.RequiresPrivilege
	}
	if hasRaw(planCfg.Warnings) {
		planMap["warnings"] = rawOrNil(planCfg.Warnings)
	}

	s.stateMu.Lock()
	if planCfg.PlanID != nil {
		planMap["plan_id"] = *planCfg.PlanID
	} else if _, ok := planMap["plan_id"]; !ok {
		s.planSeq++
		planMap["plan_id"] = fmt.Sprintf("plan-%d", s.planSeq)
	}
	if planCfg.ExpiresAt != nil {
		planMap["expires_at"] = *planCfg.ExpiresAt
	} else if _, ok := planMap["expires_at"]; !ok {
		ms := int64(300000)
		if planCfg.ExpiresInMS != nil {
			ms = *planCfg.ExpiresInMS
		}
		planMap["expires_at"] = s.now().Add(time.Duration(ms) * time.Millisecond).UTC().Format(time.RFC3339Nano)
	}
	s.stateMu.Unlock()

	values := map[string]string{
		"target_id":         targetID,
		"package_id":        packageID,
		"current_version":   current,
		"available_version": available,
		"channel":           channel,
		"manager_id":        managerID,
		"plan_id":           stringField(planMap, "plan_id", ""),
		"expires_at":        stringField(planMap, "expires_at", ""),
	}
	planMap = substitute(planMap, values).(map[string]any)
	if _, ok := planMap["plan_id"]; !ok {
		s.stateMu.Lock()
		s.planSeq++
		planMap["plan_id"] = fmt.Sprintf("plan-%d", s.planSeq)
		s.stateMu.Unlock()
	}
	if _, ok := planMap["expires_at"]; !ok {
		ms := int64(300000)
		if planCfg.ExpiresInMS != nil {
			ms = *planCfg.ExpiresInMS
		}
		planMap["expires_at"] = s.now().Add(time.Duration(ms) * time.Millisecond).UTC().Format(time.RFC3339Nano)
	}
	raw, _ := json.Marshal(planMap)
	var normalized any
	if err := json.Unmarshal(raw, &normalized); err == nil {
		if m, ok := normalized.(map[string]any); ok {
			planMap = m
		}
	}
	planID := stringField(planMap, "plan_id", "")
	var expiry time.Time
	if sAt, ok := planMap["expires_at"].(string); ok {
		if parsed, err := time.Parse(time.RFC3339Nano, sAt); err == nil {
			expiry = parsed
		}
	}
	s.stateMu.Lock()
	s.plans[planID] = &storedPlan{
		raw:       raw,
		value:     planMap,
		expiresAt: expiry,
		candidate: cand,
	}
	s.stateMu.Unlock()
	s.emitResult(req, "plan", planMap)
	s.writeAfterTerminal(req, b)
}

func (s *mockServer) handleApply(req request) {
	var in struct {
		OperationID string          `json:"operation_id"`
		Plan        json.RawMessage `json:"plan"`
	}
	_ = json.Unmarshal(req.Input, &in)
	planID := ""
	var submitted any
	if hasRaw(in.Plan) {
		_ = json.Unmarshal(in.Plan, &submitted)
		if m, ok := submitted.(map[string]any); ok {
			planID = stringField(m, "plan_id", "")
		}
	}
	s.stateMu.Lock()
	stored := s.plans[planID]
	s.stateMu.Unlock()
	if stored == nil {
		s.emitError(req, "apply", map[string]any{
			"code":           "plan_invalid",
			"message":        "apply did not reference a plan issued by this adapter",
			"retryable":      false,
			"state_modified": "no",
		})
		return
	}
	if !reflect.DeepEqual(submitted, stored.value) {
		s.emitError(req, "apply", map[string]any{
			"code":           "plan_invalid",
			"message":        "apply plan does not match the issued plan",
			"retryable":      false,
			"state_modified": "no",
		})
		return
	}
	if !stored.expiresAt.IsZero() && !s.now().Before(stored.expiresAt) {
		s.emitError(req, "apply", map[string]any{
			"code":           "plan_expired",
			"message":        "the update plan has expired",
			"retryable":      false,
			"state_modified": "no",
		})
		return
	}
	opID := in.OperationID
	if opID == "" {
		opID = "op-unknown"
	}
	op := &operationState{
		id:           opID,
		status:       "running",
		cancelCh:     make(chan struct{}),
		ignoreCancel: s.scenario.Apply.IgnoreCancel,
	}
	s.stateMu.Lock()
	s.ops[opID] = op
	s.stateMu.Unlock()

	b := &s.scenario.Apply.opBehavior
	var progress []json.RawMessage
	for _, step := range s.scenario.Apply.ProgressSteps {
		progress = append(progress, step)
	}
	s.emitBehaviorEvents(req, b, progress)

	cancelled := s.waitBehavior(b, op.cancelCh, s.scenario.Apply.IgnoreCancel)

	setStatus := func(status string, errObj json.RawMessage) {
		s.stateMu.Lock()
		op.status = status
		op.errObj = errObj
		s.stateMu.Unlock()
	}

	if cancelled {
		errObj := map[string]any{
			"code":           "cancelled",
			"message":        "operation cancelled",
			"retryable":      false,
			"state_modified": "no",
		}
		raw, _ := json.Marshal(errObj)
		setStatus("cancelled", raw)
		s.emitError(req, "apply", errObj)
		s.writeAfterTerminal(req, b)
		return
	}
	if s.finishSpecial(req, b) {
		setStatus("failed", json.RawMessage(`{"code":"adapter_protocol","message":"protocol failure"}`))
		return
	}
	if s.emitConfiguredError(req, b) {
		var errObj map[string]any
		if err := json.Unmarshal(b.Error, &errObj); err != nil {
			errObj = map[string]any{"code": "adapter_failed", "message": "mock adapter error"}
		}
		raw, _ := json.Marshal(errObj)
		setStatus("failed", raw)
		return
	}

	var data any
	if hasRaw(s.scenario.Apply.Result) {
		data = rawOrNil(s.scenario.Apply.Result)
	} else {
		cand := stored.candidate
		targetID := stringField(cand, "target_id", "com.example.app")
		packageID := stringField(cand, "package_id", targetID)
		result := map[string]any{
			"status":           stringDefault(s.scenario.Apply.Status, "updated"),
			"operation_id":     opID,
			"target_id":        targetID,
			"package_id":       packageID,
			"previous_version": stringField(cand, "current_version", "1.0.0"),
			"version":          stringField(cand, "available_version", "2.0.0"),
			"warnings":         []any{},
			"state_modified":   stringDefault(s.scenario.Apply.StateModified, "yes"),
		}
		if hasRaw(s.scenario.Apply.Warnings) {
			result["warnings"] = rawOrNil(s.scenario.Apply.Warnings)
		}
		data = result
	}
	setStatus("succeeded", nil)
	s.emitResult(req, "apply", data)
	s.writeAfterTerminal(req, b)
}

func stringDefault(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

func (s *mockServer) handleStatus(req request) {
	b := &s.scenario.Status.opBehavior
	s.emitBehaviorEvents(req, b, nil)
	if s.waitBehavior(b, nil, false) {
		return
	}
	if s.finishSpecial(req, b) {
		return
	}
	if s.emitConfiguredError(req, b) {
		return
	}
	if hasRaw(s.scenario.Status.Result) {
		s.emitResult(req, "status", rawOrNil(s.scenario.Status.Result))
		s.writeAfterTerminal(req, b)
		return
	}
	var in map[string]any
	_ = json.Unmarshal(req.Input, &in)
	opID := stringField(in, "operation_id", "")
	s.stateMu.Lock()
	op := s.ops[opID]
	var result map[string]any
	if op == nil {
		result = map[string]any{"operation_id": opID, "status": "unknown"}
	} else {
		result = map[string]any{"operation_id": opID, "status": op.status}
		if len(op.errObj) > 0 {
			result["error"] = rawOrNil(op.errObj)
		}
	}
	s.stateMu.Unlock()
	s.emitResult(req, "status", result)
	s.writeAfterTerminal(req, b)
}

func (s *mockServer) handleCancel(req request) {
	b := &s.scenario.Cancel.opBehavior
	s.emitBehaviorEvents(req, b, nil)
	if s.waitBehavior(b, nil, false) {
		return
	}
	if s.finishSpecial(req, b) {
		return
	}
	if s.emitConfiguredError(req, b) {
		return
	}
	var in map[string]any
	_ = json.Unmarshal(req.Input, &in)
	opID := stringField(in, "operation_id", "")
	accepted := s.capabilities["cancel"]
	if s.scenario.Cancel.Accepted != nil {
		accepted = *s.scenario.Cancel.Accepted
	}
	s.stateMu.Lock()
	op := s.ops[opID]
	s.stateMu.Unlock()
	if op != nil && accepted {
		op.requestCancel()
	}
	s.emitResult(req, "cancel", map[string]any{"operation_id": opID, "accepted": accepted})
	s.writeAfterTerminal(req, b)
}

func (s *mockServer) handleRollback(req request) {
	b := &s.scenario.Rollback.opBehavior
	s.emitBehaviorEvents(req, b, nil)
	if s.waitBehavior(b, nil, false) {
		return
	}
	if s.finishSpecial(req, b) {
		return
	}
	if s.emitConfiguredError(req, b) {
		return
	}
	if hasRaw(s.scenario.Rollback.Result) {
		s.emitResult(req, "rollback", rawOrNil(s.scenario.Rollback.Result))
		s.writeAfterTerminal(req, b)
		return
	}
	if !s.capabilities["rollback"] {
		s.emitError(req, "rollback", map[string]any{
			"code":           "unsupported",
			"message":        "rollback is not supported by this mock adapter",
			"retryable":      false,
			"state_modified": "no",
		})
		s.writeAfterTerminal(req, b)
		return
	}
	var in map[string]any
	_ = json.Unmarshal(req.Input, &in)
	s.stateMu.Lock()
	s.rollbackSeq++
	seq := s.rollbackSeq
	s.stateMu.Unlock()
	result := map[string]any{
		"status":           "updated",
		"operation_id":     fmt.Sprintf("rollback-%d", seq),
		"previous_version": stringField(in, "current_version", ""),
		"version":          stringField(in, "requested_version", ""),
		"warnings":         []any{},
		"state_modified":   "yes",
	}
	if v := stringField(in, "target_id", ""); v != "" {
		result["target_id"] = v
	}
	if v := stringField(in, "package_id", ""); v != "" {
		result["package_id"] = v
	}
	s.emitResult(req, "rollback", result)
	s.writeAfterTerminal(req, b)
}

func (s *mockServer) handleRefresh(req request) {
	b := &s.scenario.Refresh.opBehavior
	s.emitBehaviorEvents(req, b, nil)
	if s.waitBehavior(b, nil, false) {
		return
	}
	if s.finishSpecial(req, b) {
		return
	}
	if s.emitConfiguredError(req, b) {
		return
	}
	if hasRaw(s.scenario.Refresh.Result) {
		s.emitResult(req, "refresh", rawOrNil(s.scenario.Refresh.Result))
	} else {
		s.emitResult(req, "refresh", map[string]any{"refreshed": true, "warnings": []any{}})
	}
	s.writeAfterTerminal(req, b)
}

func (s *mockServer) handle(req request) {
	switch req.Operation {
	case "describe":
		s.handleDescribe(req)
	case "discover":
		s.handleDiscover(req)
	case "plan":
		s.handlePlan(req)
	case "apply":
		s.handleApply(req)
	case "status":
		s.handleStatus(req)
	case "cancel":
		s.handleCancel(req)
	case "rollback":
		s.handleRollback(req)
	case "refresh":
		s.handleRefresh(req)
	default:
		b := &opBehavior{}
		s.emitError(req, req.Operation, map[string]any{
			"code":           "unsupported",
			"message":        fmt.Sprintf("unknown mock operation %q", req.Operation),
			"retryable":      false,
			"state_modified": "no",
		})
		_ = b
	}
}

func main() {
	scenarioPath := flag.String("scenario", "", "path to a mock scenario JSON file")
	flag.Parse()
	if *scenarioPath == "" {
		*scenarioPath = os.Getenv("WML_ADAPTER_SCENARIO")
	}
	var sc scenarioConfig
	if *scenarioPath != "" {
		data, err := os.ReadFile(*scenarioPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "wml-adapter-mock: read scenario: %v\n", err)
			os.Exit(2)
		}
		if err := json.Unmarshal(data, &sc); err != nil {
			fmt.Fprintf(os.Stderr, "wml-adapter-mock: parse scenario: %v\n", err)
			os.Exit(2)
		}
	}
	if sc.SchemaVersion != 0 && sc.SchemaVersion != 1 {
		fmt.Fprintf(os.Stderr, "wml-adapter-mock: unsupported scenario schema %d\n", sc.SchemaVersion)
		os.Exit(2)
	}
	srv, err := newMockServer(sc, sc.RecordPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "wml-adapter-mock: %v\n", err)
		os.Exit(2)
	}
	defer srv.close()

	reader := bufio.NewReaderSize(os.Stdin, 1<<20)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				var req request
				if decErr := json.Unmarshal([]byte(trimmed), &req); decErr == nil && req.RequestID != "" {
					srv.recordRequest(req)
					srv.wg.Add(1)
					go func(r request) {
						defer srv.wg.Done()
						srv.handle(r)
					}(req)
				}
			}
		}
		if err != nil {
			if err != io.EOF {
				fmt.Fprintf(os.Stderr, "wml-adapter-mock: stdin: %v\n", err)
			}
			break
		}
	}
	done := make(chan struct{})
	go func() {
		srv.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		srv.close()
	case <-time.After(500 * time.Millisecond):
		// A hung request may keep a goroutine alive; stdin is closed so the
		// client is done. Exit without waiting for it.
	}
}
