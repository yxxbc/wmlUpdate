package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/config"
	"github.com/yxxbc/wmlUpdate/internal/event"
	"github.com/yxxbc/wmlUpdate/internal/platform"
)

func buildAdapterMock(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "cmd", "wml-adapter-mock", "main.go")); err != nil {
		t.Skipf("mock adapter source missing: %v", err)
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
	return bin
}

func adapterDescriptor(protocol string, overrides map[string]any) map[string]any {
	desc := map[string]any{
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
	for k, v := range overrides {
		desc[k] = v
	}
	return desc
}

func adapterEngineConfig(t *testing.T, scenario map[string]any, mockBin, policy, manager string) *config.Config {
	return adapterEngineConfigWithCommand(t, scenario, mockBin, policy, manager, func(path string) []string {
		return []string{"--scenario", path}
	})
}

func adapterEngineConfigWithCommand(t *testing.T, scenario map[string]any, command, policy, manager string, args func(scenarioPath string) []string) *config.Config {
	t.Helper()
	root := t.TempDir()
	target := filepath.Join(root, "app")
	if err := os.MkdirAll(filepath.Join(target, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "bin", "app"), []byte("app"), 0o755); err != nil {
		t.Fatal(err)
	}
	scenarioPath := filepath.Join(root, "scenario.json")
	data, err := json.Marshal(scenario)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scenarioPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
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
			Command:   command,
			Args:      args(scenarioPath),
			Timeout:   config.Duration(10 * time.Second),
		}},
	}
	if err := config.Prepare(cfg, root); err != nil {
		t.Fatalf("prepare adapter config: %v", err)
	}
	return cfg
}

func newAdapterEngine(t *testing.T, cfg *config.Config) *Engine {
	t.Helper()
	eng, err := New(cfg, platform.Current(), event.NewBuffer(128))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	return eng
}

func normalScenario() map[string]any {
	return map[string]any{
		"schema_version": 1,
		"descriptor":     adapterDescriptor("wml-update-adapter/v1", nil),
		"discover": map[string]any{
			"candidates": []any{map[string]any{
				"target_id": "com.example.app", "name": "Example App",
				"current_version": "1.0.0", "available_version": "2.0.0",
				"channel": "stable", "manager_id": "mock.manager",
				"summary": "Mock update", "native_reference": map[string]any{"pkg": "example-app"},
			}},
		},
		"plan":  map[string]any{"expires_in_ms": 300000},
		"apply": map[string]any{"status": "updated", "state_modified": "yes"},
	}
}

func TestAdapterIntegration(t *testing.T) {
	mockBin := buildAdapterMock(t)
	ctx := context.Background()

	t.Run("managed check plan apply recorded", func(t *testing.T) {
		sc := normalScenario()
		recordPath := filepath.Join(t.TempDir(), "record.ndjson")
		sc["record_path"] = recordPath
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "mock.manager")
		eng := newAdapterEngine(t, cfg)

		chk, err := eng.CheckDetailed(ctx, "1.0.0")
		if err != nil {
			t.Fatalf("CheckDetailed: %v", err)
		}
		if chk.Result.Status != StatusUpdateAvailable || chk.Result.LatestVersion != "2.0.0" {
			t.Fatalf("check result = %+v", chk.Result)
		}
		if chk.Result.Backend == nil || chk.Result.Backend.ID != "org.example.mock" || chk.Result.Backend.ManagerID != "mock.manager" {
			t.Fatalf("backend = %+v", chk.Result.Backend)
		}
		if chk.Result.Plan == nil || chk.Result.Plan.PlanID == "" || len(chk.Result.Plan.Changes) == 0 {
			t.Fatalf("plan = %+v", chk.Result.Plan)
		}
		if chk.Result.Target == nil || chk.Result.Target.PackageID != "com.example.app" || chk.Result.Target.Version != "2.0.0" {
			t.Fatalf("target = %+v", chk.Result.Target)
		}
		if chk.adapter == nil || len(chk.adapter.planRaw) == 0 {
			t.Fatal("checked adapter snapshot missing raw plan")
		}
		// Check is read-only: no state file should be written.
		if _, err := os.Stat(filepath.Join(cfg.StateDir, "state.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Check wrote state.json: %v", err)
		}

		res, err := eng.ApplyChecked(ctx, chk, UpdateOptions{})
		if err != nil {
			t.Fatalf("ApplyChecked: %v", err)
		}
		if res.Status != StatusUpdated || res.PreviousVersion != "1.0.0" || res.LatestVersion != "2.0.0" {
			t.Fatalf("apply result = %+v", res)
		}
		if res.OperationID == "" || res.Backend == nil || res.Plan == nil {
			t.Fatalf("apply adapter fields missing: %+v", res)
		}
		state, err := eng.Status()
		if err != nil {
			t.Fatal(err)
		}
		if state.InstalledVersion != "2.0.0" || state.LastUpdate == nil || state.LastUpdate.Strategy != "package_manager" {
			t.Fatalf("state = %+v last=%+v", state, state.LastUpdate)
		}
		if state.LastUpdate.AdapterID != "org.example.mock" || state.LastUpdate.PackageID != "com.example.app" || state.LastUpdate.OperationID == "" {
			t.Fatalf("adapter state record = %+v", state.LastUpdate)
		}

		// A second Apply of the same checked snapshot must not call apply again.
		_, err = eng.ApplyChecked(ctx, chk, UpdateOptions{})
		if CodeOf(err) != "plan_consumed" {
			t.Fatalf("second apply err = %v", err)
		}

		// The recorded apply request must carry the exact issued plan.
		data, err := os.ReadFile(recordPath)
		if err != nil {
			t.Fatal(err)
		}
		applyCount := 0
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var rec struct {
				Event     string          `json:"event"`
				Operation string          `json:"operation"`
				Input     json.RawMessage `json:"input"`
			}
			if err := json.Unmarshal([]byte(line), &rec); err != nil {
				continue
			}
			if rec.Event != "request" || rec.Operation != "apply" {
				continue
			}
			applyCount++
			var input struct {
				Plan struct {
					PlanID string `json:"plan_id"`
				} `json:"plan"`
			}
			if err := json.Unmarshal(rec.Input, &input); err != nil {
				t.Fatal(err)
			}
			if input.Plan.PlanID != chk.Result.Plan.PlanID {
				t.Fatalf("apply plan_id = %q, want %q", input.Plan.PlanID, chk.Result.Plan.PlanID)
			}
		}
		if applyCount != 1 {
			t.Fatalf("recorded apply requests = %d, want 1", applyCount)
		}
	})

	t.Run("update single call", func(t *testing.T) {
		cfg := adapterEngineConfig(t, normalScenario(), mockBin, "managed", "mock.manager")
		eng := newAdapterEngine(t, cfg)
		res, err := eng.Update(ctx, UpdateOptions{CurrentVersion: "1.0.0"})
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
		if res.Status != StatusUpdated || res.Backend == nil || res.Plan == nil {
			t.Fatalf("update result = %+v", res)
		}
		if state, _ := eng.Status(); state.InstalledVersion != "2.0.0" {
			t.Fatalf("state = %+v", state)
		}
	})

	t.Run("up to date", func(t *testing.T) {
		sc := normalScenario()
		sc["discover"] = map[string]any{"candidates": []any{}}
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "mock.manager")
		eng := newAdapterEngine(t, cfg)
		res, err := eng.Check(ctx, "1.0.0")
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != StatusUpToDate || res.Backend == nil || res.Plan != nil {
			t.Fatalf("up-to-date result = %+v", res)
		}
	})

	t.Run("plan expired before apply", func(t *testing.T) {
		sc := normalScenario()
		sc["plan"] = map[string]any{"expires_in_ms": 1000}
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "mock.manager")
		eng := newAdapterEngine(t, cfg)
		chk, err := eng.CheckDetailed(ctx, "1.0.0")
		if err != nil {
			t.Fatal(err)
		}
		base := time.Now()
		eng.now = func() time.Time { return base.Add(time.Hour) }
		_, err = eng.ApplyChecked(ctx, chk, UpdateOptions{})
		if CodeOf(err) != "plan_expired" {
			t.Fatalf("expired apply err = %v", err)
		}
	})

	t.Run("already expired plan rejected at check", func(t *testing.T) {
		sc := normalScenario()
		sc["plan"] = map[string]any{"expires_in_ms": -1000}
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "mock.manager")
		eng := newAdapterEngine(t, cfg)
		_, err := eng.Check(ctx, "1.0.0")
		if CodeOf(err) != "plan_expired" {
			t.Fatalf("check expired plan err = %v", err)
		}
	})

	t.Run("plan scope violation", func(t *testing.T) {
		sc := normalScenario()
		sc["plan"] = map[string]any{
			"expires_in_ms": 300000,
			"changes": []any{
				map[string]any{"package_id": "com.example.app", "action": "upgrade", "from": "1.0.0", "to": "2.0.0"},
				map[string]any{"package_id": "other", "action": "upgrade", "from": "1.0.0", "to": "1.1.0"},
			},
		}
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "mock.manager")
		eng := newAdapterEngine(t, cfg)
		_, err := eng.Check(ctx, "1.0.0")
		if CodeOf(err) != "plan_invalid" {
			t.Fatalf("scope violation err = %v", err)
		}
		sc["plan"] = map[string]any{
			"expires_in_ms": 300000,
			"changes": []any{
				map[string]any{"package_id": "com.example.app", "action": "remove"},
			},
		}
		cfg = adapterEngineConfig(t, sc, mockBin, "managed", "mock.manager")
		eng = newAdapterEngine(t, cfg)
		_, err = eng.Check(ctx, "1.0.0")
		if CodeOf(err) != "plan_invalid" {
			t.Fatalf("destructive change err = %v", err)
		}
	})

	t.Run("adapter error no fallback", func(t *testing.T) {
		sc := normalScenario()
		sc["apply"] = map[string]any{
			"error": map[string]any{
				"code": "dependency_conflict", "message": "Unable to resolve dependencies",
				"retryable": false, "state_modified": "no",
			},
		}
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "mock.manager")
		eng := newAdapterEngine(t, cfg)
		chk, err := eng.CheckDetailed(ctx, "1.0.0")
		if err != nil {
			t.Fatal(err)
		}
		_, err = eng.ApplyChecked(ctx, chk, UpdateOptions{})
		if CodeOf(err) != "adapter_failed" {
			t.Fatalf("apply error = %v", err)
		}
		details, ok := AdapterErrorDetailsOf(err)
		if !ok || details.AdapterCode != "dependency_conflict" || details.StateModified != "no" {
			t.Fatalf("details = %+v ok=%v", details, ok)
		}
		if state, _ := eng.Status(); state.InstalledVersion != "" {
			t.Fatalf("state modified after failed adapter apply: %+v", state)
		}
	})

	t.Run("unsupported operations and defer", func(t *testing.T) {
		cfg := adapterEngineConfig(t, normalScenario(), mockBin, "managed", "mock.manager")
		eng := newAdapterEngine(t, cfg)
		if _, err := eng.Fetch(ctx, FetchOptions{CurrentVersion: "1.0.0"}); CodeOf(err) != "adapter_unsupported" {
			t.Fatalf("fetch err = %v", err)
		}
		if _, err := eng.MarkInstalled(ctx, "2.0.0", ""); CodeOf(err) != "adapter_unsupported" {
			t.Fatalf("mark err = %v", err)
		}
		if _, err := eng.Rollback(ctx); CodeOf(err) != "adapter_unsupported" {
			t.Fatalf("rollback err = %v", err)
		}
		if _, err := eng.Update(ctx, UpdateOptions{CurrentVersion: "1.0.0", Defer: true, WaitPIDs: []int{1}}); CodeOf(err) != "adapter_unsupported" {
			t.Fatalf("defer err = %v", err)
		}
		chk, err := eng.CheckDetailed(ctx, "1.0.0")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := eng.ApplyChecked(ctx, chk, UpdateOptions{Defer: true, WaitPIDs: []int{1}}); CodeOf(err) != "adapter_unsupported" {
			t.Fatalf("defer apply err = %v", err)
		}
	})

	t.Run("rollback with capability", func(t *testing.T) {
		sc := normalScenario()
		desc := adapterDescriptor("wml-update-adapter/v1", nil)
		desc["capabilities"].(map[string]any)["rollback"] = true
		sc["descriptor"] = desc
		sc["rollback"] = map[string]any{"result": map[string]any{
			"status": "updated", "operation_id": "rb-1",
			"previous_version": "2.0.0", "version": "1.0.0",
			"warnings": []any{}, "state_modified": "yes",
		}}
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "mock.manager")
		eng := newAdapterEngine(t, cfg)
		if _, err := eng.Update(ctx, UpdateOptions{CurrentVersion: "1.0.0"}); err != nil {
			t.Fatal(err)
		}
		res, err := eng.Rollback(ctx)
		if err != nil {
			t.Fatalf("Rollback: %v", err)
		}
		if res.Status != StatusRolledBack || res.CurrentVersion != "1.0.0" || res.Backend == nil {
			t.Fatalf("rollback result = %+v", res)
		}
		if state, _ := eng.Status(); state.InstalledVersion != "1.0.0" {
			t.Fatalf("state after rollback = %+v", state)
		}
	})

	t.Run("cancel in flight", func(t *testing.T) {
		sc := normalScenario()
		sc["apply"] = map[string]any{"delay_ms": 5000, "state_modified": "no"}
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "mock.manager")
		cfg.ManagerAdapters[0].Timeout = config.Duration(10 * time.Second)
		eng := newAdapterEngine(t, cfg)
		chk, err := eng.CheckDetailed(ctx, "1.0.0")
		if err != nil {
			t.Fatal(err)
		}
		applyCtx, cancel := context.WithCancel(ctx)
		errCh := make(chan error, 1)
		go func() {
			_, err := eng.ApplyChecked(applyCtx, chk, UpdateOptions{})
			errCh <- err
		}()
		time.Sleep(80 * time.Millisecond)
		cancel()
		select {
		case err := <-errCh:
			if CodeOf(err) != "cancelled" {
				t.Fatalf("cancel err = %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("cancel did not return")
		}
	})

	t.Run("apply timeout kills adapter", func(t *testing.T) {
		sc := normalScenario()
		sc["apply"] = map[string]any{"hang": true, "state_modified": "unknown"}
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "mock.manager")
		cfg.ManagerAdapters[0].Timeout = config.Duration(150 * time.Millisecond)
		eng := newAdapterEngine(t, cfg)
		chk, err := eng.CheckDetailed(ctx, "1.0.0")
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, err = eng.ApplyChecked(ctx, chk, UpdateOptions{})
		if CodeOf(err) != "adapter_timeout" {
			t.Fatalf("timeout err = %v", err)
		}
		if time.Since(start) > 3*time.Second {
			t.Fatalf("timeout took too long: %s", time.Since(start))
		}
	})

	t.Run("invalid json protocol error", func(t *testing.T) {
		sc := normalScenario()
		sc["discover"] = map[string]any{"invalid_json": true}
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "mock.manager")
		eng := newAdapterEngine(t, cfg)
		_, err := eng.Check(ctx, "1.0.0")
		if CodeOf(err) != "adapter_protocol" {
			t.Fatalf("invalid json err = %v", err)
		}
	})

	t.Run("oversized line protocol error", func(t *testing.T) {
		sc := normalScenario()
		sc["discover"] = map[string]any{"oversized_line_bytes": 2 << 20}
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "mock.manager")
		eng := newAdapterEngine(t, cfg)
		_, err := eng.Check(ctx, "1.0.0")
		if CodeOf(err) != "adapter_protocol" {
			t.Fatalf("oversized err = %v", err)
		}
	})

	t.Run("extra terminal protocol error", func(t *testing.T) {
		sc := normalScenario()
		sc["discover"] = map[string]any{"extra_terminal": true}
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "mock.manager")
		eng := newAdapterEngine(t, cfg)
		_, err := eng.Check(ctx, "1.0.0")
		if CodeOf(err) != "adapter_protocol" {
			t.Fatalf("extra terminal err = %v", err)
		}
	})

	t.Run("unknown protocol version", func(t *testing.T) {
		sc := normalScenario()
		sc["descriptor"] = adapterDescriptor("wml-update-adapter/v2", nil)
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "mock.manager")
		eng := newAdapterEngine(t, cfg)
		_, err := eng.Check(ctx, "1.0.0")
		if CodeOf(err) != "adapter_protocol" {
			t.Fatalf("bad protocol err = %v", err)
		}
	})

	t.Run("adapter unavailable", func(t *testing.T) {
		cfg := adapterEngineConfig(t, normalScenario(), mockBin, "managed", "mock.manager")
		cfg.ManagerAdapters[0].Command = filepath.Join(t.TempDir(), "missing-adapter")
		eng := newAdapterEngine(t, cfg)
		if _, err := eng.Check(ctx, "1.0.0"); CodeOf(err) != "adapter_unavailable" {
			t.Fatalf("missing adapter err = %v", err)
		}
	})

	t.Run("apply process exits mid request", func(t *testing.T) {
		sc := normalScenario()
		exitCode := 1
		sc["apply"] = map[string]any{"exit_code": exitCode}
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "mock.manager")
		eng := newAdapterEngine(t, cfg)
		chk, err := eng.CheckDetailed(ctx, "1.0.0")
		if err != nil {
			t.Fatal(err)
		}
		_, err = eng.ApplyChecked(ctx, chk, UpdateOptions{})
		if code := CodeOf(err); code != "adapter_unavailable" {
			t.Fatalf("exit mid-request code = %q err=%v", code, err)
		}
	})

	t.Run("unknown request_id after terminal", func(t *testing.T) {
		sc := normalScenario()
		sc["discover"] = map[string]any{
			"candidates": []any{map[string]any{
				"target_id": "com.example.app", "name": "Example App",
				"current_version": "1.0.0", "available_version": "2.0.0",
				"channel": "stable", "manager_id": "mock.manager",
			}},
			"after_terminal": []any{map[string]any{
				"type": "log", "request_id": "unknown-request", "level": "info", "message": "stray",
			}},
		}
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "mock.manager")
		eng := newAdapterEngine(t, cfg)
		_, err := eng.Check(ctx, "1.0.0")
		if CodeOf(err) != "adapter_protocol" {
			t.Fatalf("stray event err = %v", err)
		}
	})

	t.Run("dependency change attributed to target is allowed", func(t *testing.T) {
		sc := normalScenario()
		sc["plan"] = map[string]any{
			"expires_in_ms": 300000,
			"changes": []any{
				map[string]any{"package_id": "com.example.app", "action": "upgrade", "from": "1.0.0", "to": "2.0.0"},
				map[string]any{"package_id": "lib-dependency", "action": "upgrade", "from": "1.0.0", "to": "1.1.0", "required_by": []any{"com.example.app"}},
			},
		}
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "mock.manager")
		eng := newAdapterEngine(t, cfg)
		chk, err := eng.CheckDetailed(ctx, "1.0.0")
		if err != nil {
			t.Fatalf("dependency plan rejected: %v", err)
		}
		if chk.Result.Plan == nil || len(chk.Result.Plan.Changes) != 2 {
			t.Fatalf("plan = %+v", chk.Result.Plan)
		}
	})
}

func TestAdapterPythonMock(t *testing.T) {
	interp, err := exec.LookPath("python3")
	if err != nil {
		interp, err = exec.LookPath("python")
	}
	if err != nil {
		t.Skip("python interpreter not installed")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "examples", "adapters", "python", "mock_adapter.py")
	if _, err := os.Stat(script); err != nil {
		t.Skipf("python mock adapter missing: %v", err)
	}
	cfg := adapterEngineConfigWithCommand(t, normalScenario(), interp, "managed", "mock.manager", func(scenarioPath string) []string {
		return []string{script, "--scenario", scenarioPath}
	})
	eng := newAdapterEngine(t, cfg)
	ctx := context.Background()
	chk, err := eng.CheckDetailed(ctx, "1.0.0")
	if err != nil {
		t.Fatalf("Python mock CheckDetailed: %v", err)
	}
	if chk.Result.Status != StatusUpdateAvailable || chk.Result.Backend == nil || chk.Result.Plan == nil {
		t.Fatalf("Python mock check result = %+v", chk.Result)
	}
	res, err := eng.ApplyChecked(ctx, chk, UpdateOptions{})
	if err != nil {
		t.Fatalf("Python mock ApplyChecked: %v", err)
	}
	if res.Status != StatusUpdated || res.CurrentVersion != "2.0.0" || res.OperationID == "" {
		t.Fatalf("Python mock apply result = %+v", res)
	}
}

func TestAdapterRoutingOwnership(t *testing.T) {
	mockBin := buildAdapterMock(t)
	ctx := context.Background()

	t.Run("canonical display name maps to id", func(t *testing.T) {
		sc := normalScenario()
		desc := adapterDescriptor("wml-update-adapter/v1", nil)
		desc["manager_ids"] = []any{"homebrew"}
		sc["descriptor"] = desc
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "Homebrew")
		eng := newAdapterEngine(t, cfg)
		r, err := eng.selectRoute(ctx, true)
		if err != nil {
			t.Fatalf("selectRoute: %v", err)
		}
		if r.kind != backendAdapter || r.owner.ID != "homebrew" || r.owner.Name != "Homebrew" {
			t.Fatalf("route = %+v", r)
		}
	})

	t.Run("dpkg does not imply spark", func(t *testing.T) {
		sc := normalScenario()
		desc := adapterDescriptor("wml-update-adapter/v1", nil)
		desc["manager_ids"] = []any{"spark.aptss"}
		sc["descriptor"] = desc
		cfg := adapterEngineConfig(t, sc, mockBin, "managed", "dpkg")
		eng := newAdapterEngine(t, cfg)
		_, err := eng.selectRoute(ctx, true)
		if CodeOf(err) != "package_managed" {
			t.Fatalf("dpkg route err = %v", err)
		}
		cfg2 := adapterEngineConfig(t, sc, mockBin, "managed", "spark.aptss")
		eng2 := newAdapterEngine(t, cfg2)
		r, err := eng2.selectRoute(ctx, true)
		if err != nil || r.kind != backendAdapter {
			t.Fatalf("spark route = %+v err=%v", r, err)
		}
	})

	t.Run("auto detect manager error and self policy", func(t *testing.T) {
		cfg := adapterEngineConfig(t, normalScenario(), mockBin, "auto", "")
		eng := newAdapterEngine(t, cfg)
		eng.DetectManager = func(context.Context, string) (string, error) {
			return "", errors.New("unknown ownership")
		}
		if _, err := eng.selectRoute(ctx, true); CodeOf(err) != "manager_detection" {
			t.Fatalf("detect error = %v", err)
		}
		eng.DetectManager = func(context.Context, string) (string, error) { return "", nil }
		r, err := eng.selectRoute(ctx, true)
		if err != nil || r.kind != backendNative {
			t.Fatalf("auto no owner route = %+v err=%v", r, err)
		}
		cfgSelf := adapterEngineConfig(t, normalScenario(), mockBin, "self", "mock.manager")
		engSelf := newAdapterEngine(t, cfgSelf)
		r, err = engSelf.selectRoute(ctx, true)
		if err != nil || r.kind != backendNative {
			t.Fatalf("self route = %+v err=%v", r, err)
		}
	})

	t.Run("multiple adapters matching same manager conflict", func(t *testing.T) {
		cfg := adapterEngineConfig(t, normalScenario(), mockBin, "managed", "mock.manager")
		second := normalScenario()
		desc := adapterDescriptor("wml-update-adapter/v1", nil)
		desc["id"] = "org.example.mock2"
		second["descriptor"] = desc
		secondPath := filepath.Join(t.TempDir(), "scenario2.json")
		data, err := json.Marshal(second)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(secondPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
		cfg.ManagerAdapters = append(cfg.ManagerAdapters, config.ManagerAdapterConfig{
			ID: "org.example.mock2", Enabled: true, Transport: "exec",
			Command: mockBin, Args: []string{"--scenario", secondPath},
			Timeout: config.Duration(10 * time.Second),
		})
		eng := newAdapterEngine(t, cfg)
		_, err = eng.Check(ctx, "1.0.0")
		if CodeOf(err) != "adapter_conflict" {
			t.Fatalf("expected adapter_conflict, got %v", err)
		}
	})
}
