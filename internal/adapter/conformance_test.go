package adapter_test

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

	"github.com/yxxbc/wmlUpdate/internal/adapter"
)

type conformanceMock struct {
	name    string
	command string
	prefix  []string
}

func conformanceMocks(t *testing.T) []conformanceMock {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	name := "wml-adapter-mock"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin := filepath.Join(t.TempDir(), name)
	cmd := exec.Command("go", "build", "-trimpath", "-o", bin, "./cmd/wml-adapter-mock")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build mock adapter: %v\n%s", err, out)
	}
	mocks := []conformanceMock{{name: "go", command: bin}}
	python, err := exec.LookPath("python3")
	if err == nil {
		script := filepath.Join(root, "examples", "adapters", "python", "mock_adapter.py")
		if _, err := os.Stat(script); err == nil {
			mocks = append(mocks, conformanceMock{name: "python", command: python, prefix: []string{script}})
		}
	}
	return mocks
}

func conformanceScenario() map[string]any {
	return map[string]any{
		"schema_version": 1,
		"descriptor": map[string]any{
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
		},
		"discover": map[string]any{"candidates": []any{map[string]any{
			"target_id": "com.example.app", "name": "Example App",
			"current_version": "1.0.0", "available_version": "2.0.0",
			"channel": "stable", "manager_id": "mock.manager",
		}}},
		"plan": map[string]any{"expires_in_ms": 300000},
		"apply": map[string]any{
			"status": "updated", "state_modified": "yes", "warnings": []any{},
			"progress_steps": []any{map[string]any{"phase": "install", "percent": 50}},
		},
	}
}

func conformanceTransport(t *testing.T, mock conformanceMock, scenario map[string]any, timeout time.Duration) *adapter.Transport {
	t.Helper()
	root := t.TempDir()
	data, err := json.Marshal(scenario)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "scenario.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	args := append(append([]string{}, mock.prefix...), "--scenario", path)
	tr, err := adapter.NewTransport(adapter.Config{
		ID:      "org.example.mock",
		Command: mock.command,
		Args:    args,
		Timeout: timeout,
	})
	if err != nil {
		t.Fatalf("NewTransport: %v", err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	return tr
}

func requireAdapterCode(t *testing.T, err error, code string) *adapter.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s, got nil", code)
	}
	var ae *adapter.Error
	if !errors.As(err, &ae) {
		t.Fatalf("error %v is not *adapter.Error", err)
	}
	if ae.Code != code {
		t.Fatalf("error code = %s (%v), want %s", ae.Code, err, code)
	}
	return ae
}

func TestAdapterTransportConformance(t *testing.T) {
	ctx := context.Background()
	for _, mock := range conformanceMocks(t) {
		mock := mock
		t.Run(mock.name, func(t *testing.T) {
			t.Run("operations and events", func(t *testing.T) {
				tr := conformanceTransport(t, mock, conformanceScenario(), 10*time.Second)
				if _, err := tr.Describe(ctx); err != nil {
					t.Fatalf("Describe: %v", err)
				}
				candidates, err := tr.Discover(ctx, adapter.DiscoverRequest{
					AppID: "com.example.app", CurrentVersion: "1.0.0", Targets: []string{"com.example.app"},
				}, nil)
				if err != nil || len(candidates) != 1 {
					t.Fatalf("Discover: %+v err=%v", candidates, err)
				}
				var events []adapter.Event
				plan, raw, err := tr.Plan(ctx, adapter.PlanRequest{
					TargetID: candidates[0].TargetID, CurrentVersion: candidates[0].CurrentVersion,
					Candidate: candidates[0],
				}, func(ev adapter.Event) { events = append(events, ev) })
				if err != nil {
					t.Fatalf("Plan: %v", err)
				}
				if plan.PlanID == "" || len(raw) == 0 {
					t.Fatalf("plan = %+v raw=%d", plan, len(raw))
				}
				result, err := tr.Apply(ctx, "op-1", raw, func(ev adapter.Event) { events = append(events, ev) })
				if err != nil {
					t.Fatalf("Apply: %v", err)
				}
				if result.Status != "updated" || result.OperationID != "op-1" {
					t.Fatalf("apply result = %+v", result)
				}
				sawProgress := false
				for _, ev := range events {
					if ev.Type == "progress" {
						sawProgress = true
					}
				}
				if !sawProgress {
					t.Fatalf("progress event missing: %+v", events)
				}
				status, err := tr.Status(ctx, "op-1")
				if err != nil || status.Status != "succeeded" {
					t.Fatalf("Status: %+v err=%v", status, err)
				}
				refresh, err := tr.Refresh(ctx)
				if err != nil || !refresh.Refreshed {
					t.Fatalf("Refresh: %+v err=%v", refresh, err)
				}
			})

			t.Run("concurrent cancel and status while apply runs", func(t *testing.T) {
				sc := conformanceScenario()
				sc["apply"] = map[string]any{
					"delay_ms": 5000, "state_modified": "no",
					"progress_steps": []any{map[string]any{"phase": "download", "percent": 10}},
				}
				tr := conformanceTransport(t, mock, sc, 10*time.Second)
				candidates, err := tr.Discover(ctx, adapter.DiscoverRequest{AppID: "com.example.app", CurrentVersion: "1.0.0"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				_, raw, err := tr.Plan(ctx, adapter.PlanRequest{
					TargetID: candidates[0].TargetID, CurrentVersion: "1.0.0", Candidate: candidates[0],
				}, nil)
				if err != nil {
					t.Fatal(err)
				}
				applyErr := make(chan error, 1)
				go func() {
					_, err := tr.Apply(ctx, "op-cancel", raw, nil)
					applyErr <- err
				}()
				time.Sleep(150 * time.Millisecond)
				status, err := tr.Status(ctx, "op-cancel")
				if err != nil || status.Status != "running" {
					t.Fatalf("running status = %+v err=%v", status, err)
				}
				cancelled, err := tr.Cancel(ctx, "op-cancel")
				if err != nil || !cancelled.Accepted {
					t.Fatalf("Cancel = %+v err=%v", cancelled, err)
				}
				select {
				case err := <-applyErr:
					ae := requireAdapterCode(t, err, adapter.CodeFailed)
					if ae.AdapterCode != "cancelled" {
						t.Fatalf("adapter code = %q, want cancelled", ae.AdapterCode)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("apply did not return after cancel")
				}
				final, err := tr.Status(ctx, "op-cancel")
				if err != nil || final.Status != "cancelled" {
					t.Fatalf("final status = %+v err=%v", final, err)
				}
			})

			t.Run("protocol faults", func(t *testing.T) {
				cases := []struct {
					name   string
					mutate func(map[string]any)
				}{
					{"invalid json", func(sc map[string]any) {
						sc["discover"] = map[string]any{"invalid_json": true}
					}},
					{"oversized line", func(sc map[string]any) {
						sc["discover"] = map[string]any{"oversized_line_bytes": adapter.MaxLineBytes + 1}
					}},
					{"duplicate terminal", func(sc map[string]any) {
						sc["discover"] = map[string]any{"extra_terminal": true}
					}},
					{"unknown request id", func(sc map[string]any) {
						sc["discover"] = map[string]any{"after_terminal": []any{
							map[string]any{"type": "log", "request_id": "unknown-request", "level": "info", "message": "stray"},
						}}
					}},
				}
				for _, tc := range cases {
					tc := tc
					t.Run(tc.name, func(t *testing.T) {
						sc := conformanceScenario()
						tc.mutate(sc)
						tr := conformanceTransport(t, mock, sc, 5*time.Second)
						_, err := tr.Discover(ctx, adapter.DiscoverRequest{AppID: "com.example.app", CurrentVersion: "1.0.0"}, nil)
						requireAdapterCode(t, err, adapter.CodeProtocol)
					})
				}
			})

			t.Run("apply timeout", func(t *testing.T) {
				sc := conformanceScenario()
				sc["apply"] = map[string]any{"hang": true, "state_modified": "unknown"}
				tr := conformanceTransport(t, mock, sc, 200*time.Millisecond)
				candidates, err := tr.Discover(ctx, adapter.DiscoverRequest{AppID: "com.example.app", CurrentVersion: "1.0.0"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				_, raw, err := tr.Plan(ctx, adapter.PlanRequest{
					TargetID: candidates[0].TargetID, CurrentVersion: "1.0.0", Candidate: candidates[0],
				}, nil)
				if err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				_, err = tr.Apply(ctx, "op-timeout", raw, nil)
				requireAdapterCode(t, err, adapter.CodeTimeout)
				if time.Since(start) > 3*time.Second {
					t.Fatalf("timeout took %s", time.Since(start))
				}
			})
		})
	}
}
