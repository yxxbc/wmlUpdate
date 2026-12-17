package wmlupdate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func buildSDKAdapterMock(t *testing.T) string {
	t.Helper()
	if _, err := os.Stat("cmd/wml-adapter-mock/main.go"); err != nil {
		t.Skipf("mock adapter source missing: %v", err)
	}
	name := "wml-adapter-mock"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin := filepath.Join(t.TempDir(), name)
	cmd := exec.Command("go", "build", "-trimpath", "-o", bin, "./cmd/wml-adapter-mock")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build mock adapter: %v\n%s", err, out)
	}
	return bin
}

func writeSDKScenario(t *testing.T, scenario map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "scenario.json")
	data, err := json.Marshal(scenario)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func sdkAdapterDescriptor() map[string]any {
	return map[string]any{
		"protocol":    "wml-update-adapter/v1",
		"id":          "org.example.mock",
		"name":        "WML Mock Adapter",
		"version":     "1.0.0",
		"manager_ids": []any{"mock.manager"},
		"capabilities": map[string]any{
			"discover": true, "plan": true, "apply": true, "progress": true,
			"status": true, "cancel": true, "rollback": false, "batch": false,
			"scoped_update": true,
		},
	}
}

func sdkAdapterConfig(t *testing.T, mockBin string, scenario map[string]any) *Config {
	t.Helper()
	root := t.TempDir()
	target := filepath.Join(root, "bin", "app")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("app"), 0o755); err != nil {
		t.Fatal(err)
	}
	scenarioPath := writeSDKScenario(t, scenario)
	return &Config{
		AppID:   "com.example.sdk.adapter",
		Channel: "stable",
		Source: SourceConfig{
			Type:        SourceStatic,
			ManifestURL: "https://updates.invalid.example/manifest.json",
		},
		Install: InstallConfig{
			Type:         InstallFile,
			Path:         target,
			UpdatePolicy: "managed",
			Manager:      "mock.manager",
		},
		StateDir: filepath.Join(root, "state"),
		ManagerAdapters: []ManagerAdapterConfig{{
			ID:        "org.example.mock",
			Enabled:   true,
			Transport: "exec",
			Command:   mockBin,
			Args:      []string{"--scenario", scenarioPath},
			Timeout:   5 * time.Second,
		}},
	}
}

func TestSDKAdapterUpdateAndErrors(t *testing.T) {
	mockBin := buildSDKAdapterMock(t)
	ctx := context.Background()

	scenario := map[string]any{
		"schema_version": 1,
		"descriptor":     sdkAdapterDescriptor(),
		"discover": map[string]any{"candidates": []any{map[string]any{
			"target_id": "com.example.app", "name": "Example App",
			"current_version": "1.0.0", "available_version": "2.0.0",
			"channel": "stable", "manager_id": "mock.manager",
			"summary": "SDK adapter update",
		}}},
		"plan":  map[string]any{"expires_in_ms": 300000},
		"apply": map[string]any{"status": "updated", "state_modified": "yes"},
	}
	u, err := New(Options{
		Config:         sdkAdapterConfig(t, mockBin, scenario),
		CurrentVersion: "1.0.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()

	update, err := u.Check(ctx)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !update.Available || update.Version != "2.0.0" || update.Backend == nil || update.Plan == nil {
		t.Fatalf("update = %+v", update)
	}
	if update.Backend.ID != "org.example.mock" || update.Plan.PlanID == "" || len(update.Plan.Changes) == 0 {
		t.Fatalf("adapter fields = %+v / %+v", update.Backend, update.Plan)
	}
	res, err := u.Apply(ctx, update, ApplyOptions{})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if res.Status != StatusUpdated || res.Version != "2.0.0" || res.OperationID == "" || res.Backend == nil || res.Plan == nil {
		t.Fatalf("result = %+v", res)
	}
	if res.Target == nil || res.Target.PackageID != "com.example.app" {
		t.Fatalf("target = %+v", res.Target)
	}
	if _, err := u.Apply(ctx, update, ApplyOptions{}); Code(err) != "plan_consumed" {
		t.Fatalf("second Apply err = %v", err)
	}

	// Error details propagate through the public error type.
	errScenario := map[string]any{
		"schema_version": 1,
		"descriptor":     sdkAdapterDescriptor(),
		"discover": map[string]any{"candidates": []any{map[string]any{
			"target_id": "com.example.app", "name": "Example App",
			"current_version": "1.0.0", "available_version": "2.0.0",
			"channel": "stable", "manager_id": "mock.manager",
		}}},
		"plan": map[string]any{"expires_in_ms": 300000},
		"apply": map[string]any{"error": map[string]any{
			"code": "permission_denied", "message": "permission denied",
			"retryable": false, "state_modified": "no",
		}},
	}
	u2, err := New(Options{Config: sdkAdapterConfig(t, mockBin, errScenario), CurrentVersion: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer u2.Close()
	update2, err := u2.Check(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = u2.Apply(ctx, update2, ApplyOptions{})
	if Code(err) != "adapter_failed" {
		t.Fatalf("code = %q err=%v", Code(err), err)
	}
	var sdkErr *Error
	if !errors.As(err, &sdkErr) || sdkErr.AdapterCode != "permission_denied" || sdkErr.StateModified != "no" || sdkErr.AdapterID != "org.example.mock" {
		t.Fatalf("sdk error = %+v", sdkErr)
	}
}
