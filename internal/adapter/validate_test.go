package adapter

import (
	"encoding/json"
	"strings"
	"testing"
)

func testDescriptor(overrides map[string]any) []byte {
	desc := map[string]any{
		"protocol":    ProtocolV1,
		"id":          "org.example.mock",
		"name":        "Mock",
		"version":     "1.0.0",
		"manager_ids": []string{"mock.manager"},
		"capabilities": map[string]any{
			"discover": true, "plan": true, "apply": true, "progress": true,
			"status": true, "cancel": true, "rollback": false, "batch": false,
			"scoped_update": true,
		},
	}
	for k, v := range overrides {
		desc[k] = v
	}
	data, _ := json.Marshal(desc)
	return data
}

func TestValidateDescriptor(t *testing.T) {
	desc, err := ValidateDescriptor(testDescriptor(nil), "org.example.mock")
	if err != nil {
		t.Fatal(err)
	}
	if desc.ID != "org.example.mock" || len(desc.ManagerIDs) != 1 || !desc.Capabilities.ScopedUpdate {
		t.Fatalf("descriptor = %+v", desc)
	}
	if _, err := ValidateDescriptor(testDescriptor(map[string]any{"protocol": "wml-update-adapter/v2"}), "org.example.mock"); err == nil {
		t.Fatal("wrong protocol accepted")
	}
	if _, err := ValidateDescriptor(testDescriptor(nil), "org.example.other"); err == nil || !strings.Contains(err.Error(), "configured id") {
		t.Fatalf("id mismatch err = %v", err)
	}
	if _, err := ValidateDescriptor(testDescriptor(map[string]any{"manager_ids": []string{}}), "org.example.mock"); err == nil {
		t.Fatal("empty manager_ids accepted")
	}
	if _, err := ValidateDescriptor(testDescriptor(map[string]any{"manager_ids": []string{"a", "a"}}), "org.example.mock"); err == nil {
		t.Fatal("duplicate manager_ids accepted")
	}
	if _, err := ValidateDescriptor(testDescriptor(map[string]any{"id": "no-dot"}), "no-dot"); err == nil {
		t.Fatal("non-namespaced adapter id accepted")
	}
}

func TestValidatePlanAndScopeData(t *testing.T) {
	plan := map[string]any{
		"plan_id":    "plan-1",
		"expires_at": "2030-01-01T00:00:00Z",
		"targets": []any{map[string]any{
			"target_id": "com.example.app", "package_id": "app", "available_version": "2.0.0",
		}},
		"changes":            []any{map[string]any{"package_id": "app", "action": "upgrade", "from": "1.0.0", "to": "2.0.0"}},
		"download_size":      10,
		"requires_privilege": true,
		"warnings":           []string{"careful"},
	}
	raw, _ := json.Marshal(plan)
	got, err := ValidatePlan(raw)
	if err != nil || got.PlanID != "plan-1" || len(got.Changes) != 1 {
		t.Fatalf("plan = %+v err=%v", got, err)
	}
	plan["changes"] = []any{map[string]any{"package_id": "app", "action": "explode"}}
	raw, _ = json.Marshal(plan)
	if _, err := ValidatePlan(raw); err == nil {
		t.Fatal("invalid action accepted")
	}
	plan["changes"] = []any{map[string]any{"package_id": "app", "action": "upgrade"}}
	plan["expires_at"] = "not-a-time"
	raw, _ = json.Marshal(plan)
	if _, err := ValidatePlan(raw); err == nil {
		t.Fatal("invalid expires_at accepted")
	}
	plan["expires_at"] = "2030-01-01T00:00:00Z"
	delete(plan, "warnings")
	raw, _ = json.Marshal(plan)
	if _, err := ValidatePlan(raw); err == nil {
		t.Fatal("missing required warnings accepted")
	}
	plan["warnings"] = []string{}
	plan["targets"] = []any{}
	raw, _ = json.Marshal(plan)
	if _, err := ValidatePlan(raw); err == nil {
		t.Fatal("empty targets accepted")
	}
}

func TestParseEventLine(t *testing.T) {
	good := []string{
		`{"type":"progress","request_id":"r1","phase":"download","percent":45}`,
		`{"type":"log","request_id":"r1","level":"info","message":"hi"}`,
		`{"type":"warning","request_id":"r1","message":"warn"}`,
		`{"type":"result","request_id":"r1","data":{"ok":true}}`,
		`{"type":"error","request_id":"r1","error":{"code":"dependency_conflict","message":"no","retryable":true,"state_modified":"no"}}`,
	}
	for _, line := range good {
		if _, err := parseEventLine([]byte(line)); err != nil {
			t.Fatalf("parse %s: %v", line, err)
		}
	}
	bad := []string{
		``,
		`not json`,
		`{"type":"mystery","request_id":"r1"}`,
		`{"type":"progress","request_id":"r1","phase":"x"}`,
		`{"type":"progress","request_id":"r1","phase":"x","percent":101}`,
		`{"type":"log","request_id":"r1","level":"loud","message":"x"}`,
		`{"type":"result","request_id":"r1","data":[]}`,
		`{"type":"error","request_id":"r1","error":{"code":"Bad","message":"x"}}`,
		`{"type":"log","request_id":"","level":"info","message":"x"}`,
	}
	for _, line := range bad {
		if _, err := parseEventLine([]byte(line)); err == nil {
			t.Fatalf("invalid line accepted: %s", line)
		}
	}
}

func TestValidateApplyResultAndCancel(t *testing.T) {
	good := `{"status":"updated","operation_id":"op-1","version":"2.0.0","warnings":[],"state_modified":"yes"}`
	if _, err := ValidateApplyResult([]byte(good)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{"status":"weird","operation_id":"op-1","warnings":[],"state_modified":"yes"}`,
		`{"status":"updated","operation_id":"op-1","version":"v2.0.0","warnings":[],"state_modified":"yes"}`,
		`{"status":"updated","operation_id":"op-1","warnings":[]}`,
		`{"status":"updated","operation_id":"op-1","warnings":[],"state_modified":"maybe"}`,
	} {
		if _, err := ValidateApplyResult([]byte(bad)); err == nil {
			t.Fatalf("invalid apply result accepted: %s", bad)
		}
	}
	if _, err := ValidateCancelOutput([]byte(`{"operation_id":"op-1","accepted":true}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateCancelOutput([]byte(`{"operation_id":"op-1"}`)); err == nil {
		t.Fatal("missing accepted accepted")
	}
}

func TestBaselineEnvStripsSecrets(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "ghp_secret")
	t.Setenv("WML_UPDATE_TOKEN", "api_secret")
	t.Setenv("HOME", "/home/tester")
	env := BaselineEnv(map[string]string{"ADAPTER_SETTING": "yes"})
	joined := strings.Join(env, "\n")
	for _, forbidden := range []string{"GITHUB_TOKEN", "WML_UPDATE_TOKEN", "ghp_secret", "api_secret"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("baseline env leaked %q", forbidden)
		}
	}
	if !strings.Contains(joined, "ADAPTER_SETTING=yes") {
		t.Fatalf("explicit adapter env missing: %v", env)
	}
}
