package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestHelperProcess is the failing installer child used by drill scenarios.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	if len(args) >= 3 && args[0] == "__fault_install" {
		runFaultInstall(args[1], args[2])
		os.Exit(1)
	}
	os.Exit(2)
}

type testEnv struct {
	ws    *Workspace
	ctrl  *Controller
	sched *Scheduler
	feed  *httptest.Server
}

func newTestEnv(t *testing.T, scenario string) *testEnv {
	return newTestEnvOptions(t, scenario, WorkspaceOptions{PayloadSize: 16 << 10, ThrottleBytes: 0})
}

func newTestEnvOptions(t *testing.T, scenario string, opts WorkspaceOptions) *testEnv {
	t.Helper()
	ws, err := NewWorkspace(t.TempDir(), opts)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	ws.FaultRunner = func(mode, target string) FaultSpec {
		return FaultSpec{
			Command: os.Args[0],
			Args:    []string{"-test.run=TestHelperProcess", "--", "__fault_install", mode, target},
			Env:     map[string]string{"GO_WANT_HELPER_PROCESS": "1"},
		}
	}
	feed := httptest.NewServer(ws.FeedHandler())
	ws.FeedBaseURL = feed.URL + "/feed"
	ctrl, err := NewController(ws, scenario)
	if err != nil {
		feed.Close()
		t.Fatalf("NewController: %v", err)
	}
	sched := NewScheduler(ctrl, ws.Channel)
	ctrl.SetScheduler(sched)
	env := &testEnv{ws: ws, ctrl: ctrl, sched: sched, feed: feed}
	t.Cleanup(func() {
		sched.Close()
		ctrl.Close()
		feed.Close()
	})
	return env
}

func waitState(t *testing.T, c *Controller, want State, timeout time.Duration) Snapshot {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var snap Snapshot
	for {
		snap = c.Snapshot()
		if snap.State == want {
			return snap
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for state %s (current %s; failure %+v; path %v; logs %v)",
				want, snap.State, snap.Failure, statePath(snap), snap.Logs)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func statePath(snap Snapshot) []string {
	out := []string{string(StateIdle)}
	for _, tr := range snap.Transitions {
		out = append(out, string(tr.To))
	}
	return out
}

func requirePath(t *testing.T, snap Snapshot, want ...string) {
	t.Helper()
	got := statePath(snap)
	if !slices.Equal(got, want) {
		t.Fatalf("state path = %v, want %v", got, want)
	}
}

func runToReady(t *testing.T, env *testEnv) Snapshot {
	t.Helper()
	if err := env.ctrl.StartCheck("manual"); err != nil {
		t.Fatalf("StartCheck: %v", err)
	}
	snap := waitState(t, env.ctrl, StateAwaitingConsent, 15*time.Second)
	if snap.Update == nil || snap.Update.Version != "2.0.0" {
		t.Fatalf("update view = %+v", snap.Update)
	}
	if err := env.ctrl.Consent(true); err != nil {
		t.Fatalf("Consent: %v", err)
	}
	snap = waitState(t, env.ctrl, StateReadyToInstall, 15*time.Second)
	return snap
}

func TestStateMachineTable(t *testing.T) {
	if len(stateOrder) != 14 {
		t.Fatalf("stateOrder has %d states, want 14", len(stateOrder))
	}
	for _, st := range stateOrder {
		info, ok := findStateInfo(st)
		if !ok {
			t.Fatalf("missing StateInfo for %s", st)
		}
		if info.Terminal != isTerminal(st) {
			t.Fatalf("terminal mismatch for %s", st)
		}
		if isTerminal(st) && len(info.Next) != 0 {
			t.Fatalf("terminal state %s has outgoing transitions %v", st, info.Next)
		}
	}
	allowed := map[[2]State]bool{
		{StateIdle, StateChecking}:                   true,
		{StateChecking, StateUpToDate}:               true,
		{StateChecking, StateUpdateAvailable}:        true,
		{StateChecking, StateFailed}:                 true,
		{StateUpdateAvailable, StateAwaitingConsent}: true,
		{StateAwaitingConsent, StateDownloading}:     true,
		{StateAwaitingConsent, StateIdle}:            true,
		{StateDownloading, StateVerifying}:           true,
		{StateVerifying, StateReadyToInstall}:        true,
		{StateVerifying, StateFailed}:                true,
		{StateReadyToInstall, StateWaitingForExit}:   true,
		{StateReadyToInstall, StateInstalling}:       true,
		{StateWaitingForExit, StateInstalling}:       true,
		{StateInstalling, StateCompleted}:            true,
		{StateInstalling, StateRecovering}:           true,
		{StateRecovering, StateRolledBack}:           true,
		{StateRecovering, StateFailed}:               true,
	}
	for _, from := range stateOrder {
		for _, to := range stateOrder {
			if got, want := canTransition(from, to), allowed[[2]State{from, to}]; got != want {
				t.Fatalf("canTransition(%s, %s) = %v, want %v", from, to, got, want)
			}
		}
	}
	if canTransition(StateFailed, StateIdle) || canTransition(StateCompleted, StateInstalling) {
		t.Fatal("terminal state must not transition")
	}
}

func findStateInfo(st State) (StateInfo, bool) {
	for _, info := range stateInfos() {
		if info.ID == string(st) {
			return info, true
		}
	}
	return StateInfo{}, false
}

func parseStateDiagram(text string) (map[[2]string]bool, error) {
	edges := map[[2]string]bool{}
	sawHeader := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if line == "stateDiagram-v2" {
			sawHeader = true
			continue
		}
		if !sawHeader {
			return nil, fmt.Errorf("state diagram line before header: %q", line)
		}
		parts := strings.Split(line, "-->")
		if len(parts) != 2 {
			return nil, fmt.Errorf("invalid state diagram line: %q", line)
		}
		from := strings.TrimSpace(parts[0])
		to := strings.TrimSpace(parts[1])
		if from == "[*]" {
			if to != string(StateIdle) {
				return nil, fmt.Errorf("start state is %q, want Idle", to)
			}
			continue
		}
		if to == "[*]" {
			if !isTerminal(State(from)) {
				return nil, fmt.Errorf("non-terminal state %q points to [*]", from)
			}
			continue
		}
		edges[[2]string{from, to}] = true
	}
	return edges, nil
}

func canonicalEdges() map[[2]string]bool {
	edges := map[[2]string]bool{}
	for from, next := range allowedTransitions {
		for _, to := range next {
			edges[[2]string{string(from), string(to)}] = true
		}
	}
	return edges
}

func equalEdges(a, b map[[2]string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for key := range a {
		if !b[key] {
			return false
		}
	}
	return true
}

func TestStateMachineDocsAndMeta(t *testing.T) {
	// The Mermaid block in the design doc must match the controller table.
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "zh", "kit.md"))
	if err != nil {
		t.Fatalf("read kit.md: %v", err)
	}
	block := regexp.MustCompile("(?s)```mermaid\\s*\\n(stateDiagram-v2.*?)```").FindSubmatch(raw)
	if block == nil {
		t.Fatal("docs/zh/kit.md has no stateDiagram-v2 block")
	}
	docsEdges, err := parseStateDiagram(string(block[1]))
	if err != nil {
		t.Fatalf("docs state diagram: %v", err)
	}
	if canonical := canonicalEdges(); !equalEdges(docsEdges, canonical) {
		t.Fatalf("docs state diagram edges = %v, want %v", docsEdges, canonical)
	}
	if docsEdges, err := parseStateDiagram(stateDiagramText); err != nil {
		t.Fatalf("derived state diagram: %v", err)
	} else if canonical := canonicalEdges(); !equalEdges(docsEdges, canonical) {
		t.Fatalf("generated state diagram edges = %v, want %v", docsEdges, canonical)
	}

	// Meta groups, tones and next lists are the single source for the UI.
	seen := map[string]int{}
	for _, group := range stateGroups() {
		if strings.TrimSpace(group.Label) == "" || len(group.States) == 0 {
			t.Fatalf("invalid state group: %+v", group)
		}
		for _, id := range group.States {
			if _, ok := findStateInfo(State(id)); !ok {
				t.Fatalf("state group %q references unknown state %q", group.Label, id)
			}
			seen[id]++
		}
	}
	for _, st := range stateOrder {
		if seen[string(st)] != 1 {
			t.Fatalf("state %s appears %d times in groups, want 1", st, seen[string(st)])
		}
		info, _ := findStateInfo(st)
		if info.Group == "" || info.Tone == "" || info.Title == "" || info.Summary == "" {
			t.Fatalf("incomplete StateInfo for %s: %+v", st, info)
		}
		if info.Tone != stateTone(st) {
			t.Fatalf("tone mismatch for %s", st)
		}
	}
	if strings.Contains(stateDiagramText, "\n\n") {
		t.Fatal("derived state diagram has empty lines")
	}
}

func TestUIDrivesStateLayoutFromMeta(t *testing.T) {
	page := string(indexHTML)
	if strings.Contains(page, "const stateGroups") || strings.Contains(page, "toneByState") {
		t.Fatal("UI still hardcodes state groups or tones instead of consuming meta")
	}
	if !strings.Contains(page, "meta.state_groups") || !strings.Contains(page, "info.tone") {
		t.Fatal("UI does not consume state_groups and tone from /api/meta")
	}
}

func markdownTableRows(t *testing.T, doc, sectionHeading string) [][]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "zh", doc))
	if err != nil {
		t.Fatalf("read docs/zh/%s: %v", doc, err)
	}
	text := string(raw)
	start := strings.Index(text, "## "+sectionHeading)
	if start < 0 {
		t.Fatalf("docs/zh/%s missing section %q", doc, sectionHeading)
	}
	section := text[start:]
	rest := section[len("## "+sectionHeading):]
	if end := strings.Index(rest, "\n## "); end >= 0 {
		section = section[:len("## "+sectionHeading)+end]
	}
	var rows [][]string
	for _, line := range strings.Split(section, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") || !strings.HasSuffix(line, "|") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if len(cells) == 0 || cells[0] == "" || strings.HasPrefix(cells[0], "---") {
			continue
		}
		rows = append(rows, cells)
	}
	if len(rows) < 2 {
		t.Fatalf("docs/zh/%s section %q has no table", doc, sectionHeading)
	}
	return rows[1:] // skip header row
}

func TestEcosystemMatrixMatchesCatalogAndDocs(t *testing.T) {
	type catalogFile struct {
		Surfaces []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"surfaces"`
		Adapters []struct {
			ID       string `json:"id"`
			Language string `json:"language"`
			Status   string `json:"status"`
		} `json:"adapters"`
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "ecosystem", "catalog.json"))
	if err != nil {
		t.Fatalf("read ecosystem catalog: %v", err)
	}
	var cat catalogFile
	if err := json.Unmarshal(raw, &cat); err != nil {
		t.Fatalf("parse ecosystem catalog: %v", err)
	}
	surfaces := map[string]string{}
	for _, s := range cat.Surfaces {
		surfaces[s.ID] = s.Status
	}
	adapters := map[string]string{}
	for _, a := range cat.Adapters {
		adapters[a.ID] = a.Status
	}

	rows := ecosystemMatrix()
	if len(rows) == 0 {
		t.Fatal("empty ecosystem matrix")
	}
	for _, row := range rows {
		switch row.Ecosystem {
		case "Go", "Wails":
			if surfaces["go-sdk"] != "stable" && surfaces["go-sdk"] != "official" {
				t.Fatalf("go-sdk surface status = %q, app row %s claims %q", surfaces["go-sdk"], row.Ecosystem, row.Status)
			}
			if row.Status != "available" || row.StatusLabel != "可用" {
				t.Fatalf("%s row status = %s/%s, want available/可用", row.Ecosystem, row.Status, row.StatusLabel)
			}
		case "Python":
			if adapters["python"] != "verified" || row.Status != "verified" || row.StatusLabel != "已验证" {
				t.Fatalf("Python row %+v does not match catalog adapter %q", row, adapters["python"])
			}
		case "Node.js":
			if adapters["node"] != "verified" || row.Status != "verified" || row.StatusLabel != "已验证" {
				t.Fatalf("Node.js row %+v does not match catalog adapter %q", row, adapters["node"])
			}
		case "C#":
			if adapters["csharp"] != "verified" || row.Status != "verified" || row.StatusLabel != "已验证" {
				t.Fatalf("C# row %+v does not match catalog adapter %q", row, adapters["csharp"])
			}
			if _, err := os.Stat(filepath.Join("..", "..", "examples", "csharp")); err != nil {
				t.Fatalf("C# example directory missing: %v", err)
			}
		case "Rust", "Java", "Ruby", "Deno", "Perl", "Swift", "PHP":
			id := map[string]string{
				"Rust": "rust", "Java": "java", "Ruby": "ruby", "Deno": "deno", "Perl": "perl",
				"Swift": "swift", "PHP": "php",
			}[row.Ecosystem]
			if adapters[id] != "verified" || row.Status != "verified" || row.StatusLabel != "已验证" {
				t.Fatalf("%s row %+v does not match catalog adapter %q", row.Ecosystem, row, adapters[id])
			}
		case "Tauri", "Electron", "Qt / GPUI":
			if row.Status != "planned" || row.StatusLabel != "规划中" {
				t.Fatalf("%s row status = %s/%s, want planned/规划中", row.Ecosystem, row.Status, row.StatusLabel)
			}
		default:
			t.Fatalf("unhandled ecosystem row %q", row.Ecosystem)
		}
	}

	// The design-doc priority table is the human-facing mirror of the app matrix.
	docRows := markdownTableRows(t, "kit.md", "生态接入优先级")
	docByEco := map[string][]string{}
	for _, cells := range docRows {
		if len(cells) < 4 {
			t.Fatalf("malformed ecosystem doc row: %v", cells)
		}
		if _, dup := docByEco[cells[0]]; dup {
			t.Fatalf("duplicate ecosystem doc row %q", cells[0])
		}
		docByEco[cells[0]] = cells
	}
	if len(docByEco) != len(rows) {
		t.Fatalf("docs table has %d rows, app matrix has %d", len(docByEco), len(rows))
	}
	for _, row := range rows {
		cells, ok := docByEco[row.Ecosystem]
		if !ok {
			t.Fatalf("docs table is missing ecosystem %q", row.Ecosystem)
		}
		if cells[1] != row.Integration || cells[2] != row.Priority || cells[3] != row.StatusLabel {
			t.Fatalf("docs row %v != app row (%s, %s, %s)", cells[:4], row.Integration, row.Priority, row.StatusLabel)
		}
	}
}

func TestScenarioCatalogMatchesDocs(t *testing.T) {
	rows := markdownTableRows(t, "showcase.md", "演示场景")
	docIDs := map[string]bool{}
	for _, cells := range rows {
		if len(cells) < 4 {
			t.Fatalf("malformed scenario doc row: %v", cells)
		}
		id := strings.Trim(cells[0], "`")
		docIDs[id] = true
	}
	appIDs := scenarioIDs()
	if len(docIDs) != len(appIDs) {
		t.Fatalf("docs scenarios = %v, app scenarios = %v", docIDs, appIDs)
	}
	for _, id := range appIDs {
		if !docIDs[id] {
			t.Fatalf("app scenario %q missing from docs/zh/showcase.md", id)
		}
		sc, _ := scenarioByID(id)
		if strings.TrimSpace(sc.Title) == "" || strings.TrimSpace(sc.Summary) == "" {
			t.Fatalf("scenario %q missing title/summary", id)
		}
	}
}

func TestInvalidActions(t *testing.T) {
	env := newTestEnv(t, "normal")
	if err := env.ctrl.ReadyInstallNow(); !isConflict(err) {
		t.Fatalf("ReadyInstallNow in Idle err = %v", err)
	}
	if err := env.ctrl.ReadyWaitExit(); !isConflict(err) {
		t.Fatalf("ReadyWaitExit in Idle err = %v", err)
	}
	if err := env.ctrl.SimulateExit(); !isConflict(err) {
		t.Fatalf("SimulateExit in Idle err = %v", err)
	}
	if err := env.ctrl.Consent(true); !isConflict(err) {
		t.Fatalf("Consent in Idle err = %v", err)
	}
	if err := env.ctrl.Cancel(); !isConflict(err) {
		t.Fatalf("Cancel in Idle err = %v", err)
	}
	if err := env.ctrl.StartCheck("manual"); err != nil {
		t.Fatalf("StartCheck: %v", err)
	}
	if err := env.ctrl.StartCheck("manual"); !isConflict(err) {
		t.Fatalf("second StartCheck err = %v", err)
	}
	waitState(t, env.ctrl, StateAwaitingConsent, 15*time.Second)
	if err := env.ctrl.Reset("normal"); !isConflict(err) {
		t.Fatalf("Reset in AwaitingConsent err = %v", err)
	}
	if err := env.ctrl.Consent(true); err != nil {
		t.Fatalf("Consent: %v", err)
	}
	waitState(t, env.ctrl, StateReadyToInstall, 15*time.Second)
	if err := env.ctrl.Reset("normal"); !isConflict(err) {
		t.Fatalf("Reset in ReadyToInstall err = %v", err)
	}
	// Choosing wait_exit then install_now must be rejected.
	if err := env.ctrl.ReadyWaitExit(); err != nil {
		t.Fatalf("ReadyWaitExit: %v", err)
	}
	if err := env.ctrl.ReadyInstallNow(); !isConflict(err) {
		t.Fatalf("ReadyInstallNow in WaitingForExit err = %v", err)
	}
}

func isConflict(err error) bool {
	return err != nil && strings.Contains(err.Error(), "action is not allowed")
}

func TestNormalUpdateWaitExitAndPreserve(t *testing.T) {
	env := newTestEnv(t, "normal")
	snap := runToReady(t, env)
	requirePath(t, snap,
		"Idle", "Checking", "UpdateAvailable", "AwaitingConsent",
		"Downloading", "Verifying", "ReadyToInstall")

	if err := env.ctrl.ReadyWaitExit(); err != nil {
		t.Fatalf("ReadyWaitExit: %v", err)
	}
	snap = waitState(t, env.ctrl, StateWaitingForExit, 5*time.Second)
	if err := env.ctrl.SimulateExit(); err != nil {
		t.Fatalf("SimulateExit: %v", err)
	}
	snap = waitState(t, env.ctrl, StateCompleted, 15*time.Second)
	requirePath(t, snap,
		"Idle", "Checking", "UpdateAvailable", "AwaitingConsent",
		"Downloading", "Verifying", "ReadyToInstall", "WaitingForExit",
		"Installing", "Completed")

	version, err := env.ws.ReadInstalledVersion()
	if err != nil || version != "2.0.0" {
		t.Fatalf("installed version = %q, %v", version, err)
	}
	if _, err := os.Stat(filepath.Join(env.ws.Target, "payload.bin")); err != nil {
		t.Fatalf("new payload missing: %v", err)
	}
	preserved, err := os.ReadFile(filepath.Join(env.ws.Target, "data", "user.json"))
	if err != nil || !strings.Contains(string(preserved), "user data") {
		t.Fatalf("preserved data = %q, %v", preserved, err)
	}
	if _, err := os.Stat(filepath.Join(env.ws.Target, "legacy-only.txt")); !os.IsNotExist(err) {
		t.Fatalf("legacy-only.txt should be removed by directory replace (err=%v)", err)
	}
	if snap.Result == nil || snap.Result.Status != "updated" || snap.Result.Version != "2.0.0" {
		t.Fatalf("result = %+v", snap.Result)
	}
	if snap.InstalledVersion != "2.0.0" {
		t.Fatalf("snapshot installed version = %q", snap.InstalledVersion)
	}
	if !snap.Lifecycle.Simulated || snap.Lifecycle.ConfirmedVersion != "2.0.0" || snap.Lifecycle.ExitCount != 1 {
		t.Fatalf("lifecycle = %+v", snap.Lifecycle)
	}
	if !snap.Terminal || !snap.Actions.Reset || snap.Actions.Check {
		t.Fatalf("terminal=%v actions=%+v", snap.Terminal, snap.Actions)
	}

	// A new session restores the seeded target and clears terminal state.
	if err := env.ctrl.Reset("normal"); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	snap = env.ctrl.Snapshot()
	if snap.State != StateIdle || snap.CurrentVersion != "1.0.0" || len(snap.Transitions) != 0 {
		t.Fatalf("after reset: state=%s version=%s transitions=%d", snap.State, snap.CurrentVersion, len(snap.Transitions))
	}
	if version, _ := env.ws.ReadInstalledVersion(); version != "1.0.0" {
		t.Fatalf("target after reset = %q", version)
	}
	leftovers, err := filepath.Glob(filepath.Join(env.ws.Root, ".wml-update-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("SDK backup/stage siblings left after reset: %v", leftovers)
	}
}

func TestNormalUpdateInstallNow(t *testing.T) {
	env := newTestEnv(t, "normal")
	runToReady(t, env)
	if err := env.ctrl.ReadyInstallNow(); err != nil {
		t.Fatalf("ReadyInstallNow: %v", err)
	}
	snap := waitState(t, env.ctrl, StateCompleted, 15*time.Second)
	requirePath(t, snap,
		"Idle", "Checking", "UpdateAvailable", "AwaitingConsent",
		"Downloading", "Verifying", "ReadyToInstall", "Installing", "Completed")
	if snap.Lifecycle.ExitCount != 0 {
		t.Fatalf("exit count = %d, want 0", snap.Lifecycle.ExitCount)
	}
	if version, _ := env.ws.ReadInstalledVersion(); version != "2.0.0" {
		t.Fatalf("installed version = %q", version)
	}
}

func TestUpToDate(t *testing.T) {
	env := newTestEnv(t, "uptodate")
	if err := env.ctrl.StartCheck("manual"); err != nil {
		t.Fatalf("StartCheck: %v", err)
	}
	snap := waitState(t, env.ctrl, StateUpToDate, 15*time.Second)
	requirePath(t, snap, "Idle", "Checking", "UpToDate")
	if snap.Result == nil || snap.Result.Status != "up_to_date" {
		t.Fatalf("result = %+v", snap.Result)
	}
	if snap.Update != nil {
		t.Fatalf("unexpected update view on up-to-date: %+v", snap.Update)
	}
	if version, _ := env.ws.ReadInstalledVersion(); version != "1.0.0" {
		t.Fatalf("target changed to %q", version)
	}

	// The scheduler's startup check drives the same transition, default-off
	// until explicitly configured.
	if view := env.sched.View(); view.Enabled || view.IntervalSeconds != 30 || view.StartupCheck {
		t.Fatalf("default scheduler view = %+v", view)
	}
	if err := env.sched.Configure(true, 100*time.Millisecond, false); err == nil {
		t.Fatal("scheduler accepted an interval below the minimum")
	}
	if err := env.ctrl.Reset("uptodate"); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if err := env.sched.Configure(true, time.Second, true); err != nil {
		t.Fatalf("Configure scheduler: %v", err)
	}
	snap = waitState(t, env.ctrl, StateUpToDate, 15*time.Second)
	requirePath(t, snap, "Idle", "Checking", "UpToDate")
	view := env.sched.View()
	if !view.Enabled || !view.StartupCheck || view.NextCheck == "" || view.Channel != "stable" {
		t.Fatalf("scheduler view = %+v", view)
	}
	if err := env.sched.Configure(false, time.Second, false); err != nil {
		t.Fatalf("disable scheduler: %v", err)
	}
	if view := env.sched.View(); view.Enabled || view.NextCheck != "" {
		t.Fatalf("disabled scheduler view = %+v", view)
	}
}

func TestDeclineConsentReturnsToIdle(t *testing.T) {
	env := newTestEnv(t, "normal")
	if err := env.ctrl.StartCheck("manual"); err != nil {
		t.Fatalf("StartCheck: %v", err)
	}
	waitState(t, env.ctrl, StateAwaitingConsent, 15*time.Second)
	if err := env.ctrl.Consent(false); err != nil {
		t.Fatalf("Consent(false): %v", err)
	}
	snap := waitState(t, env.ctrl, StateIdle, 5*time.Second)
	requirePath(t, snap, "Idle", "Checking", "UpdateAvailable", "AwaitingConsent", "Idle")
	if snap.Update != nil || snap.Result != nil || snap.Failure != nil {
		t.Fatalf("unexpected state after decline: %+v", snap)
	}
	if !snap.Actions.Check || !snap.Actions.Reset {
		t.Fatalf("actions after decline = %+v", snap.Actions)
	}
	if version, _ := env.ws.ReadInstalledVersion(); version != "1.0.0" {
		t.Fatalf("target changed to %q", version)
	}
}

func TestIntegrityFailure(t *testing.T) {
	env := newTestEnv(t, "integrity")
	if err := env.ctrl.StartCheck("manual"); err != nil {
		t.Fatalf("StartCheck: %v", err)
	}
	waitState(t, env.ctrl, StateAwaitingConsent, 15*time.Second)
	if err := env.ctrl.Consent(true); err != nil {
		t.Fatalf("Consent: %v", err)
	}
	snap := waitState(t, env.ctrl, StateFailed, 20*time.Second)
	requirePath(t, snap,
		"Idle", "Checking", "UpdateAvailable", "AwaitingConsent",
		"Downloading", "Verifying", "Failed")
	if snap.Failure == nil || snap.Failure.Code != "integrity" {
		t.Fatalf("failure = %+v", snap.Failure)
	}
	if snap.Result != nil {
		t.Fatalf("unexpected result = %+v", snap.Result)
	}
	if version, _ := env.ws.ReadInstalledVersion(); version != "1.0.0" {
		t.Fatalf("target changed to %q", version)
	}
	if _, err := os.Stat(filepath.Join(env.ws.Target, "payload.bin")); !os.IsNotExist(err) {
		t.Fatalf("tampered payload touched target: %v", err)
	}
	if !snap.Actions.Reset || snap.Actions.Check {
		t.Fatalf("actions = %+v", snap.Actions)
	}
}

func TestRollbackDrill(t *testing.T) {
	env := newTestEnv(t, "rollback")
	runToReady(t, env)
	if err := env.ctrl.ReadyInstallNow(); err != nil {
		t.Fatalf("ReadyInstallNow: %v", err)
	}
	snap := waitState(t, env.ctrl, StateRolledBack, 20*time.Second)
	requirePath(t, snap,
		"Idle", "Checking", "UpdateAvailable", "AwaitingConsent",
		"Downloading", "Verifying", "ReadyToInstall", "Installing",
		"Recovering", "RolledBack")
	if snap.Result == nil || snap.Result.Status != "rolled_back" || snap.Result.Version != "1.0.0" {
		t.Fatalf("result = %+v", snap.Result)
	}
	if snap.Failure != nil {
		t.Fatalf("unexpected failure = %+v", snap.Failure)
	}
	if version, _ := env.ws.ReadInstalledVersion(); version != "1.0.0" {
		t.Fatalf("target version = %q", version)
	}
	if _, err := os.Stat(filepath.Join(env.ws.Target, "data", "user.json")); err != nil {
		t.Fatalf("old target data missing: %v", err)
	}
}

func TestRecoveryFailedDrill(t *testing.T) {
	env := newTestEnv(t, "recovery_failed")
	runToReady(t, env)
	if err := env.ctrl.ReadyInstallNow(); err != nil {
		t.Fatalf("ReadyInstallNow: %v", err)
	}
	snap := waitState(t, env.ctrl, StateFailed, 20*time.Second)
	requirePath(t, snap,
		"Idle", "Checking", "UpdateAvailable", "AwaitingConsent",
		"Downloading", "Verifying", "ReadyToInstall", "Installing",
		"Recovering", "Failed")
	if snap.Failure == nil || snap.Failure.Code != "install" {
		t.Fatalf("failure = %+v", snap.Failure)
	}
	if !strings.Contains(snap.Failure.Message, "无法确认旧版本") {
		t.Fatalf("failure message = %q", snap.Failure.Message)
	}
	if version, _ := env.ws.ReadInstalledVersion(); version != "corrupted" {
		t.Fatalf("target version = %q, want corrupted", version)
	}
}

func TestCancelDownload(t *testing.T) {
	env := newTestEnvOptions(t, "normal", WorkspaceOptions{
		PayloadSize:   128 << 10,
		ThrottleBytes: 16 << 10,
	})
	if err := env.ctrl.StartCheck("manual"); err != nil {
		t.Fatalf("StartCheck: %v", err)
	}
	waitState(t, env.ctrl, StateAwaitingConsent, 15*time.Second)
	if err := env.ctrl.Consent(true); err != nil {
		t.Fatalf("Consent: %v", err)
	}
	waitState(t, env.ctrl, StateDownloading, 5*time.Second)
	if err := env.ctrl.Cancel(); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	snap := waitState(t, env.ctrl, StateFailed, 10*time.Second)
	requirePath(t, snap,
		"Idle", "Checking", "UpdateAvailable", "AwaitingConsent",
		"Downloading", "Verifying", "Failed")
	if snap.Failure == nil || snap.Failure.Code != "cancelled" {
		t.Fatalf("failure = %+v", snap.Failure)
	}
	if version, _ := env.ws.ReadInstalledVersion(); version != "1.0.0" {
		t.Fatalf("target changed to %q", version)
	}
}

func TestSignedFeedAndTamper(t *testing.T) {
	env := newTestEnv(t, "normal")
	pubRaw, err := base64.StdEncoding.DecodeString(env.ws.PublicKey)
	if err != nil || len(pubRaw) != ed25519.PublicKeySize {
		t.Fatalf("public key decode: %v len=%d", err, len(pubRaw))
	}
	pub := ed25519.PublicKey(pubRaw)

	for _, id := range []string{"normal", "uptodate", "integrity"} {
		dir := filepath.Join(env.ws.FeedDir, id)
		raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
		if err != nil {
			t.Fatalf("%s manifest: %v", id, err)
		}
		sigText, err := os.ReadFile(filepath.Join(dir, "manifest.json.sig"))
		if err != nil {
			t.Fatalf("%s sig: %v", id, err)
		}
		sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigText)))
		if err != nil {
			t.Fatalf("%s sig decode: %v", id, err)
		}
		if !ed25519.Verify(pub, raw, sig) {
			t.Fatalf("%s manifest signature did not verify over exact bytes", id)
		}
		var m demoManifest
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("%s manifest parse: %v", id, err)
		}
		if len(m.Assets) != 1 {
			t.Fatalf("%s manifest assets = %d", id, len(m.Assets))
		}
		asset, err := os.ReadFile(filepath.Join(dir, m.Assets[0].Name))
		if err != nil {
			t.Fatalf("%s asset: %v", id, err)
		}
		sum := sha256.Sum256(asset)
		got := hex.EncodeToString(sum[:])
		if id == "integrity" {
			if got == m.Assets[0].SHA256 {
				t.Fatal("integrity scenario asset should not match the signed manifest hash")
			}
			if int64(len(asset)) != m.Assets[0].Size {
				t.Fatal("integrity scenario should keep the same byte length")
			}
		} else if got != m.Assets[0].SHA256 || int64(len(asset)) != m.Assets[0].Size {
			t.Fatalf("%s asset hash/size mismatch: got %s/%d want %s/%d", id, got, len(asset), m.Assets[0].SHA256, m.Assets[0].Size)
		}
	}

	// Manifest ETag caching: second conditional request returns 304.
	url := env.feed.URL + "/feed/normal/manifest.json"
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	etag := resp.Header.Get("ETag")
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if etag == "" {
		t.Fatal("manifest response has no ETag")
	}
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("If-None-Match", etag)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("conditional manifest status = %d, want 304", resp.StatusCode)
	}
}

func TestHTTPServerAuthAndEvents(t *testing.T) {
	env := newTestEnv(t, "normal")
	const token = "showcase-test-token-0123456789"
	ui := NewServer(env.ctrl, env.sched, env.ws, token)
	srv := httptest.NewServer(ui.Handler())
	defer srv.Close()

	// No token: page and API are rejected.
	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET / without token = %d", resp.StatusCode)
	}
	resp, err = http.Get(srv.URL + "/api/state")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /api/state without token = %d", resp.StatusCode)
	}

	// Page with token and security headers.
	resp, err = http.Get(srv.URL + "/?token=" + token)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("WML Showcase")) {
		t.Fatalf("GET / with token = %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Security-Policy"); got == "" {
		t.Fatal("missing CSP header")
	}
	if got := resp.Header.Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Fatalf("Cache-Control = %q", got)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("unexpected CORS header %q", got)
	}

	post := func(path string, payload any, withToken bool) (int, map[string]any) {
		data, _ := json.Marshal(payload)
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if withToken {
			req.Header.Set("X-Showcase-Token", token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	if code, out := post("/api/action", map[string]any{"action": "check"}, false); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated action = %d %v", code, out)
	}
	if code, _ := post("/api/action", map[string]any{"action": "bogus"}, true); code != http.StatusBadRequest {
		t.Fatalf("unknown action = %d", code)
	}
	if code, _ := post("/api/action", map[string]any{"action": "check", "unknown": 1}, true); code != http.StatusBadRequest {
		t.Fatalf("unknown field action = %d", code)
	}
	code, out := post("/api/action", map[string]any{"action": "check"}, true)
	if code != http.StatusOK || out["state"] == nil {
		t.Fatalf("check action = %d %v", code, out)
	}
	waitState(t, env.ctrl, StateAwaitingConsent, 15*time.Second)

	// SSE sends the current snapshot immediately.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/events?token="+token, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(resp.Body)
	eventLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read SSE event: %v", err)
	}
	if strings.TrimSpace(eventLine) != "event: state" {
		t.Fatalf("first SSE line = %q", eventLine)
	}
	dataLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read SSE data: %v", err)
	}
	if !strings.HasPrefix(dataLine, "data: {") {
		t.Fatalf("SSE data line = %q", dataLine)
	}
	cancel()
	resp.Body.Close()

	// Conflict mapping for an invalid state action.
	code, out = post("/api/action", map[string]any{"action": "install_now"}, true)
	if code != http.StatusConflict {
		t.Fatalf("conflict action = %d %v", code, out)
	}
	_ = fmt.Sprint(out)
}
