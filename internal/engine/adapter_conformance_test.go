package engine

// Conformance coverage for the WUAP v1 mock adapters. These tests live in a
// separate file from the core adapter implementation and exercise the same
// scenarios against the Go and Python mock implementations.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/config"
	"github.com/yxxbc/wmlUpdate/internal/event"
	"github.com/yxxbc/wmlUpdate/internal/platform"
)

type conformanceImpl struct {
	name    string
	command string
	prefix  []string
}

func conformanceImplementations(t *testing.T) []conformanceImpl {
	t.Helper()
	goBin := buildAdapterMock(t)
	impls := []conformanceImpl{{name: "go", command: goBin}}
	python, err := exec.LookPath("python3")
	if err == nil {
		root, err := filepath.Abs(filepath.Join("..", ".."))
		if err != nil {
			t.Fatal(err)
		}
		script := filepath.Join(root, "examples", "adapters", "python", "mock_adapter.py")
		if _, err := os.Stat(script); err == nil {
			impls = append(impls, conformanceImpl{
				name:    "python",
				command: python,
				prefix:  []string{script},
			})
		}
	}
	return impls
}

func conformanceDescriptor(protocol string) map[string]any {
	return map[string]any{
		"protocol":    protocol,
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

func conformanceCandidate() map[string]any {
	return map[string]any{
		"target_id":         "com.example.app",
		"name":              "Example App",
		"current_version":   "1.0.0",
		"available_version": "2.0.0",
		"channel":           "stable",
		"manager_id":        "mock.manager",
		"summary":           "Mock update",
		"native_reference":  map[string]any{"pkg": "example-app"},
	}
}

func conformanceScenario() map[string]any {
	return map[string]any{
		"schema_version": 1,
		"descriptor":     conformanceDescriptor("wml-update-adapter/v1"),
		"describe": map[string]any{
			"events": []any{map[string]any{"type": "log", "level": "info", "message": "describe"}},
		},
		"discover": map[string]any{
			"candidates": []any{conformanceCandidate()},
			"events":     []any{map[string]any{"type": "log", "level": "info", "message": "discover"}},
		},
		"plan": map[string]any{"expires_in_ms": 300000},
		"apply": map[string]any{
			"status":         "updated",
			"state_modified": "yes",
			"warnings":       []any{},
			"progress_steps": []any{
				map[string]any{"phase": "download", "percent": 40},
				map[string]any{"phase": "install", "percent": 100},
			},
		},
		"status": map[string]any{}, "cancel": map[string]any{},
		"rollback": map[string]any{}, "refresh": map[string]any{},
	}
}

type conformanceSetup struct {
	engine     *Engine
	cfg        *config.Config
	recordPath string
}

func newConformanceSetup(t *testing.T, impl conformanceImpl, scenario map[string]any, policy, manager string) conformanceSetup {
	t.Helper()
	root := t.TempDir()
	target := filepath.Join(root, "app")
	if err := os.MkdirAll(filepath.Join(target, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "bin", "app"), []byte("app"), 0o755); err != nil {
		t.Fatal(err)
	}
	recordPath := filepath.Join(root, "record.ndjson")
	if _, exists := scenario["record_path"]; !exists {
		scenario["record_path"] = recordPath
	}
	data, err := json.Marshal(scenario)
	if err != nil {
		t.Fatal(err)
	}
	scenarioPath := filepath.Join(root, "scenario.json")
	if err := os.WriteFile(scenarioPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	args := append(append([]string{}, impl.prefix...), "--scenario", scenarioPath)
	cfg := &config.Config{
		SchemaVersion:  config.CurrentSchemaVersion,
		AppID:          "com.example.adapter",
		Channel:        "stable",
		CurrentVersion: "1.0.0",
		StateDir:       filepath.Join(root, "state"),
		Source: config.SourceConfig{
			Type:        "static",
			ManifestURL: "https://updates.invalid.example/stable/manifest.json",
		},
		Install: config.InstallConfig{
			Type:         "file",
			Path:         filepath.Join(target, "bin", "app"),
			UpdatePolicy: policy,
			Manager:      manager,
		},
		ManagerAdapters: []config.ManagerAdapterConfig{{
			ID:        "org.example.mock",
			Enabled:   true,
			Transport: "exec",
			Command:   impl.command,
			Args:      args,
			Timeout:   config.Duration(10 * time.Second),
		}},
	}
	if err := config.Prepare(cfg, root); err != nil {
		t.Fatalf("prepare conformance config: %v", err)
	}
	eng, err := New(cfg, platform.Current(), event.NewBuffer(256))
	if err != nil {
		t.Fatalf("new engine: %v", err)
	}
	t.Cleanup(eng.Close)
	return conformanceSetup{engine: eng, cfg: cfg, recordPath: recordPath}
}

type conformanceRecord struct {
	Event     string          `json:"event"`
	Operation string          `json:"operation"`
	RequestID string          `json:"request_id"`
	Input     json.RawMessage `json:"input"`
}

func conformanceRecords(t *testing.T, path string) []conformanceRecord {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []conformanceRecord
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var rec conformanceRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode record %q: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

func conformanceCountOperation(t *testing.T, path, operation string) int {
	t.Helper()
	count := 0
	for _, rec := range conformanceRecords(t, path) {
		if rec.Event == "request" && rec.Operation == operation {
			count++
		}
	}
	return count
}

func conformanceRequireCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s, got nil", code)
	}
	if got := CodeOf(err); got != code {
		t.Fatalf("error code = %s (%v), want %s", got, err, code)
	}
}

func conformanceUpdateResult(t *testing.T, eng *Engine, current string) *Check {
	t.Helper()
	chk, err := eng.CheckDetailed(context.Background(), current)
	if err != nil {
		t.Fatalf("CheckDetailed(%s): %v", current, err)
	}
	if chk.Result.Status != StatusUpdateAvailable || chk.Result.LatestVersion != "2.0.0" {
		t.Fatalf("check result = %+v", chk.Result)
	}
	if chk.Result.Backend == nil || chk.Result.Backend.ID != "org.example.mock" {
		t.Fatalf("backend = %+v", chk.Result.Backend)
	}
	if chk.Result.Plan == nil || chk.Result.Plan.PlanID == "" {
		t.Fatalf("plan = %+v", chk.Result.Plan)
	}
	if chk.Result.Target == nil || chk.Result.Target.PackageID == "" {
		t.Fatalf("target = %+v", chk.Result.Target)
	}
	return chk
}

func TestAdapterConformanceMocks(t *testing.T) {
	for _, impl := range conformanceImplementations(t) {
		impl := impl
		t.Run(impl.name, func(t *testing.T) {
			t.Run("normal check apply and plan binding", func(t *testing.T) {
				sc := conformanceScenario()
				setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
				chk := conformanceUpdateResult(t, setup.engine, "1.0.0")
				if _, err := os.Stat(filepath.Join(setup.cfg.StateDir, "state.json")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("Check wrote state.json: %v", err)
				}
				res, err := setup.engine.ApplyChecked(context.Background(), chk, UpdateOptions{})
				if err != nil {
					t.Fatalf("ApplyChecked: %v", err)
				}
				if res.Status != StatusUpdated || res.PreviousVersion != "1.0.0" || res.LatestVersion != "2.0.0" {
					t.Fatalf("apply result = %+v", res)
				}
				if res.OperationID == "" || res.Backend == nil || res.Plan == nil {
					t.Fatalf("adapter result fields missing: %+v", res)
				}
				state, err := setup.engine.Status()
				if err != nil {
					t.Fatal(err)
				}
				if state.InstalledVersion != "2.0.0" || state.LastUpdate == nil ||
					state.LastUpdate.Strategy != "package_manager" ||
					state.LastUpdate.AdapterID != "org.example.mock" ||
					state.LastUpdate.TargetID != "com.example.app" ||
					state.LastUpdate.OperationID == "" {
					t.Fatalf("state = %+v last = %+v", state, state.LastUpdate)
				}
				_, err = setup.engine.ApplyChecked(context.Background(), chk, UpdateOptions{})
				conformanceRequireCode(t, err, "plan_consumed")
				if got := conformanceCountOperation(t, setup.recordPath, "apply"); got != 1 {
					t.Fatalf("apply requests = %d, want 1", got)
				}
				nativeReferenceSeen := false
				for _, rec := range conformanceRecords(t, setup.recordPath) {
					if rec.Event != "request" || rec.Operation != "plan" {
						continue
					}
					var input struct {
						Candidate struct {
							NativeReference map[string]any `json:"native_reference"`
						} `json:"candidate"`
					}
					if err := json.Unmarshal(rec.Input, &input); err != nil {
						t.Fatal(err)
					}
					if input.Candidate.NativeReference["pkg"] == "example-app" {
						nativeReferenceSeen = true
					}
				}
				if !nativeReferenceSeen {
					t.Fatalf("plan did not preserve native_reference: %+v", conformanceRecords(t, setup.recordPath))
				}
				planID := chk.Result.Plan.PlanID
				found := false
				for _, rec := range conformanceRecords(t, setup.recordPath) {
					if rec.Event != "request" || rec.Operation != "apply" {
						continue
					}
					var input struct {
						Plan struct {
							PlanID string `json:"plan_id"`
						} `json:"plan"`
					}
					if err := json.Unmarshal(rec.Input, &input); err != nil {
						t.Fatal(err)
					}
					if input.Plan.PlanID != planID {
						t.Fatalf("apply plan_id = %q, want %q", input.Plan.PlanID, planID)
					}
					found = true
				}
				if !found {
					t.Fatal("no apply request recorded")
				}
			})

			t.Run("update single call", func(t *testing.T) {
				setup := newConformanceSetup(t, impl, conformanceScenario(), "managed", "mock.manager")
				res, err := setup.engine.Update(context.Background(), UpdateOptions{CurrentVersion: "1.0.0"})
				if err != nil {
					t.Fatalf("Update: %v", err)
				}
				if res.Status != StatusUpdated || res.LatestVersion != "2.0.0" || res.Backend == nil || res.Plan == nil || res.OperationID == "" {
					t.Fatalf("update result = %+v", res)
				}
				if got := conformanceCountOperation(t, setup.recordPath, "apply"); got != 1 {
					t.Fatalf("apply requests = %d, want 1", got)
				}
				state, err := setup.engine.Status()
				if err != nil || state.InstalledVersion != "2.0.0" {
					t.Fatalf("state = %+v err=%v", state, err)
				}
			})

			t.Run("capability rejections", func(t *testing.T) {
				t.Run("scoped update required", func(t *testing.T) {
					sc := conformanceScenario()
					desc := conformanceDescriptor("wml-update-adapter/v1")
					desc["capabilities"].(map[string]any)["scoped_update"] = false
					sc["descriptor"] = desc
					setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
					_, err := setup.engine.Check(context.Background(), "1.0.0")
					conformanceRequireCode(t, err, "adapter_unsupported")
				})
				t.Run("apply capability", func(t *testing.T) {
					sc := conformanceScenario()
					desc := conformanceDescriptor("wml-update-adapter/v1")
					desc["capabilities"].(map[string]any)["apply"] = false
					sc["descriptor"] = desc
					setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
					chk := conformanceUpdateResult(t, setup.engine, "1.0.0")
					_, err := setup.engine.ApplyChecked(context.Background(), chk, UpdateOptions{})
					conformanceRequireCode(t, err, "adapter_unsupported")
					if got := conformanceCountOperation(t, setup.recordPath, "apply"); got != 0 {
						t.Fatalf("apply requests = %d, want 0", got)
					}
				})
				t.Run("discover capability", func(t *testing.T) {
					sc := conformanceScenario()
					desc := conformanceDescriptor("wml-update-adapter/v1")
					desc["capabilities"].(map[string]any)["discover"] = false
					sc["descriptor"] = desc
					setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
					_, err := setup.engine.Check(context.Background(), "1.0.0")
					conformanceRequireCode(t, err, "adapter_unsupported")
				})
			})

			t.Run("candidate validation", func(t *testing.T) {
				t.Run("manager id mismatch", func(t *testing.T) {
					sc := conformanceScenario()
					candidate := conformanceCandidate()
					candidate["manager_id"] = "other.manager"
					sc["discover"] = map[string]any{"candidates": []any{candidate}}
					setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
					_, err := setup.engine.Check(context.Background(), "1.0.0")
					conformanceRequireCode(t, err, "adapter_protocol")
				})
				t.Run("multiple candidates", func(t *testing.T) {
					sc := conformanceScenario()
					sc["discover"] = map[string]any{"candidates": []any{conformanceCandidate(), conformanceCandidate()}}
					setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
					_, err := setup.engine.Check(context.Background(), "1.0.0")
					conformanceRequireCode(t, err, "adapter_protocol")
				})
			})

			t.Run("plan target validation", func(t *testing.T) {
				t.Run("multiple targets", func(t *testing.T) {
					sc := conformanceScenario()
					target := func(version string) map[string]any {
						return map[string]any{
							"target_id": "com.example.app", "package_id": "com.example.app",
							"current_version": "1.0.0", "available_version": version,
						}
					}
					sc["plan"] = map[string]any{
						"expires_in_ms": 300000,
						"targets":       []any{target("2.0.0"), target("2.0.0")},
					}
					setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
					_, err := setup.engine.Check(context.Background(), "1.0.0")
					conformanceRequireCode(t, err, "plan_invalid")
				})
				t.Run("no target change", func(t *testing.T) {
					sc := conformanceScenario()
					sc["plan"] = map[string]any{
						"expires_in_ms": 300000,
						"changes": []any{
							map[string]any{"package_id": "extra.pkg", "action": "upgrade", "from": "1.0.0", "to": "1.1.0", "required_by": []any{"com.example.app"}},
						},
					}
					setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
					_, err := setup.engine.Check(context.Background(), "1.0.0")
					conformanceRequireCode(t, err, "plan_invalid")
				})
			})

			t.Run("rollback capability", func(t *testing.T) {
				sc := conformanceScenario()
				desc := conformanceDescriptor("wml-update-adapter/v1")
				desc["capabilities"].(map[string]any)["rollback"] = true
				sc["descriptor"] = desc
				sc["rollback"] = map[string]any{"result": map[string]any{
					"status": "updated", "operation_id": "rollback-1",
					"previous_version": "2.0.0", "version": "1.0.0",
					"warnings": []any{}, "state_modified": "yes",
				}}
				setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
				if _, err := setup.engine.Update(context.Background(), UpdateOptions{CurrentVersion: "1.0.0"}); err != nil {
					t.Fatalf("Update: %v", err)
				}
				res, err := setup.engine.Rollback(context.Background())
				if err != nil {
					t.Fatalf("Rollback: %v", err)
				}
				if res.Status != StatusRolledBack || res.CurrentVersion != "1.0.0" || res.Backend == nil {
					t.Fatalf("rollback result = %+v", res)
				}
			})

			t.Run("up to date", func(t *testing.T) {
				sc := conformanceScenario()
				sc["discover"] = map[string]any{"candidates": []any{}}
				setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
				res, err := setup.engine.Check(context.Background(), "1.0.0")
				if err != nil {
					t.Fatal(err)
				}
				if res.Status != StatusUpToDate || res.Backend == nil || res.Plan != nil {
					t.Fatalf("up-to-date result = %+v", res)
				}
				if got := conformanceCountOperation(t, setup.recordPath, "plan"); got != 0 {
					t.Fatalf("plan requests = %d, want 0", got)
				}
			})

			t.Run("adapter apply errors keep metadata", func(t *testing.T) {
				for _, tc := range []struct {
					code      string
					retryable bool
					state     string
				}{
					{"dependency_conflict", true, "no"},
					{"permission_denied", false, "no"},
				} {
					tc := tc
					t.Run(tc.code, func(t *testing.T) {
						sc := conformanceScenario()
						sc["apply"] = map[string]any{
							"error": map[string]any{
								"code": tc.code, "message": "mock native failure",
								"retryable": tc.retryable, "state_modified": tc.state,
							},
						}
						setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
						chk := conformanceUpdateResult(t, setup.engine, "1.0.0")
						_, err := setup.engine.ApplyChecked(context.Background(), chk, UpdateOptions{})
						conformanceRequireCode(t, err, "adapter_failed")
						details, ok := AdapterErrorDetailsOf(err)
						if !ok || details.AdapterCode != tc.code || details.Retryable != tc.retryable || details.StateModified != tc.state {
							t.Fatalf("details = %+v ok=%v", details, ok)
						}
						if state, _ := setup.engine.Status(); state.InstalledVersion != "" {
							t.Fatalf("state changed after failed apply: %+v", state)
						}
					})
				}
			})

			t.Run("discover network error", func(t *testing.T) {
				sc := conformanceScenario()
				sc["discover"] = map[string]any{"error": map[string]any{
					"code": "network_error", "message": "native index unavailable",
					"retryable": true, "state_modified": "no",
				}}
				setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
				_, err := setup.engine.Check(context.Background(), "1.0.0")
				conformanceRequireCode(t, err, "adapter_failed")
				details, ok := AdapterErrorDetailsOf(err)
				if !ok || details.AdapterCode != "network_error" || !details.Retryable {
					t.Fatalf("details = %+v ok=%v", details, ok)
				}
				if got := conformanceCountOperation(t, setup.recordPath, "apply"); got != 0 {
					t.Fatalf("apply requests = %d, want 0", got)
				}
			})

			t.Run("protocol edge cases", func(t *testing.T) {
				cases := []struct {
					name   string
					mutate func(map[string]any)
				}{
					{"invalid json", func(sc map[string]any) {
						sc["discover"] = map[string]any{"invalid_json": true}
					}},
					{"oversized line", func(sc map[string]any) {
						sc["discover"] = map[string]any{"oversized_line_bytes": 1<<20 + 1}
					}},
					{"duplicate terminal", func(sc map[string]any) {
						sc["discover"] = map[string]any{"extra_terminal": true}
					}},
					{"unknown request id", func(sc map[string]any) {
						sc["discover"] = map[string]any{"after_terminal": []any{
							map[string]any{"type": "log", "request_id": "unknown-request", "level": "info", "message": "stray"},
						}}
					}},
					{"unknown protocol version", func(sc map[string]any) {
						sc["descriptor"] = conformanceDescriptor("wml-update-adapter/v2")
					}},
				}
				for _, tc := range cases {
					tc := tc
					t.Run(tc.name, func(t *testing.T) {
						sc := conformanceScenario()
						tc.mutate(sc)
						setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
						_, err := setup.engine.Check(context.Background(), "1.0.0")
						conformanceRequireCode(t, err, "adapter_protocol")
					})
				}
			})

			t.Run("describe crash is unavailable", func(t *testing.T) {
				sc := conformanceScenario()
				sc["describe"] = map[string]any{"exit_code": 9}
				setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
				_, err := setup.engine.Check(context.Background(), "1.0.0")
				conformanceRequireCode(t, err, "adapter_unavailable")
			})

			t.Run("plan expiry and scope", func(t *testing.T) {
				t.Run("expired before apply", func(t *testing.T) {
					sc := conformanceScenario()
					sc["plan"] = map[string]any{"expires_in_ms": 60000}
					setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
					chk := conformanceUpdateResult(t, setup.engine, "1.0.0")
					base := time.Now()
					setup.engine.now = func() time.Time { return base.Add(2 * time.Hour) }
					_, err := setup.engine.ApplyChecked(context.Background(), chk, UpdateOptions{})
					conformanceRequireCode(t, err, "plan_expired")
					if got := conformanceCountOperation(t, setup.recordPath, "apply"); got != 0 {
						t.Fatalf("apply requests = %d, want 0", got)
					}
				})
				t.Run("already expired", func(t *testing.T) {
					sc := conformanceScenario()
					sc["plan"] = map[string]any{"expires_in_ms": -1000}
					setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
					_, err := setup.engine.Check(context.Background(), "1.0.0")
					conformanceRequireCode(t, err, "plan_expired")
				})
				t.Run("unattributed extra change", func(t *testing.T) {
					sc := conformanceScenario()
					sc["plan"] = map[string]any{
						"expires_in_ms": 300000,
						"changes": []any{
							map[string]any{"package_id": "com.example.app", "action": "upgrade", "from": "1.0.0", "to": "2.0.0"},
							map[string]any{"package_id": "extra.pkg", "action": "upgrade", "from": "1.0.0", "to": "1.1.0"},
						},
					}
					setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
					_, err := setup.engine.Check(context.Background(), "1.0.0")
					conformanceRequireCode(t, err, "plan_invalid")
				})
				t.Run("destructive target change", func(t *testing.T) {
					sc := conformanceScenario()
					sc["plan"] = map[string]any{
						"expires_in_ms": 300000,
						"changes": []any{
							map[string]any{"package_id": "com.example.app", "action": "remove"},
						},
					}
					setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
					_, err := setup.engine.Check(context.Background(), "1.0.0")
					conformanceRequireCode(t, err, "plan_invalid")
				})
				t.Run("target version mismatch", func(t *testing.T) {
					sc := conformanceScenario()
					sc["plan"] = map[string]any{
						"expires_in_ms": 300000,
						"targets": []any{map[string]any{
							"target_id": "com.example.app", "package_id": "com.example.app",
							"current_version": "1.0.0", "available_version": "3.0.0",
						}},
					}
					setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
					_, err := setup.engine.Check(context.Background(), "1.0.0")
					conformanceRequireCode(t, err, "plan_invalid")
				})
			})

			t.Run("cancel in flight", func(t *testing.T) {
				sc := conformanceScenario()
				sc["apply"] = map[string]any{"delay_ms": 5000, "state_modified": "no"}
				setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
				chk := conformanceUpdateResult(t, setup.engine, "1.0.0")
				applyCtx, cancel := context.WithCancel(context.Background())
				errCh := make(chan error, 1)
				go func() {
					_, err := setup.engine.ApplyChecked(applyCtx, chk, UpdateOptions{})
					errCh <- err
				}()
				time.Sleep(150 * time.Millisecond)
				cancel()
				select {
				case err := <-errCh:
					conformanceRequireCode(t, err, "cancelled")
				case <-time.After(8 * time.Second):
					t.Fatal("cancel did not return")
				}
			})

			t.Run("apply timeout", func(t *testing.T) {
				sc := conformanceScenario()
				sc["apply"] = map[string]any{"hang": true, "state_modified": "unknown"}
				setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
				setup.cfg.ManagerAdapters[0].Timeout = config.Duration(250 * time.Millisecond)
				// Rebuild the engine with the shorter timeout.
				eng, err := New(setup.cfg, platform.Current(), event.NewBuffer(64))
				if err != nil {
					t.Fatal(err)
				}
				defer eng.Close()
				chk := conformanceUpdateResult(t, eng, "1.0.0")
				start := time.Now()
				_, err = eng.ApplyChecked(context.Background(), chk, UpdateOptions{})
				conformanceRequireCode(t, err, "adapter_timeout")
				if elapsed := time.Since(start); elapsed > 4*time.Second {
					t.Fatalf("timeout took %s", elapsed)
				}
			})

			t.Run("apply crash reports unknown state", func(t *testing.T) {
				sc := conformanceScenario()
				sc["apply"] = map[string]any{
					"events":    []any{map[string]any{"type": "progress", "phase": "install", "percent": 25}},
					"exit_code": 9,
				}
				setup := newConformanceSetup(t, impl, sc, "managed", "mock.manager")
				chk := conformanceUpdateResult(t, setup.engine, "1.0.0")
				_, err := setup.engine.ApplyChecked(context.Background(), chk, UpdateOptions{})
				conformanceRequireCode(t, err, "adapter_unavailable")
				details, ok := AdapterErrorDetailsOf(err)
				if !ok || details.StateModified != "unknown" {
					t.Fatalf("crash details = %+v ok=%v", details, ok)
				}
				if state, _ := setup.engine.Status(); state.InstalledVersion != "" {
					t.Fatalf("state changed after crash: %+v", state)
				}
			})

			t.Run("adapter route rejects unsupported operations", func(t *testing.T) {
				setup := newConformanceSetup(t, impl, conformanceScenario(), "managed", "mock.manager")
				ctx := context.Background()
				if _, err := setup.engine.Fetch(ctx, FetchOptions{CurrentVersion: "1.0.0"}); CodeOf(err) != "adapter_unsupported" {
					t.Fatalf("fetch err = %v", err)
				}
				if _, err := setup.engine.MarkInstalled(ctx, "2.0.0", ""); CodeOf(err) != "adapter_unsupported" {
					t.Fatalf("mark err = %v", err)
				}
				if _, err := setup.engine.Rollback(ctx); CodeOf(err) != "adapter_unsupported" {
					t.Fatalf("rollback err = %v", err)
				}
				if _, err := setup.engine.Update(ctx, UpdateOptions{CurrentVersion: "1.0.0", Defer: true, WaitPIDs: []int{os.Getpid()}}); CodeOf(err) != "adapter_unsupported" {
					t.Fatalf("defer update err = %v", err)
				}
				chk := conformanceUpdateResult(t, setup.engine, "1.0.0")
				if _, err := setup.engine.ApplyChecked(ctx, chk, UpdateOptions{Defer: true}); CodeOf(err) != "adapter_unsupported" {
					t.Fatalf("defer apply err = %v", err)
				}
			})

			t.Run("concurrent checks share the adapter safely", func(t *testing.T) {
				setup := newConformanceSetup(t, impl, conformanceScenario(), "managed", "mock.manager")
				const workers = 6
				var wg sync.WaitGroup
				errs := make(chan error, workers)
				for i := 0; i < workers; i++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						_, err := setup.engine.Check(context.Background(), "1.0.0")
						errs <- err
					}()
				}
				wg.Wait()
				close(errs)
				for err := range errs {
					if err != nil {
						t.Fatalf("concurrent Check: %v", err)
					}
				}
			})
		})
	}
}
