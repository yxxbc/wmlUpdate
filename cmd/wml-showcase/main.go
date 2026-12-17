// Command wml-showcase runs the curated WML Showcase scenarios against a real
// signed loopback feed and records reproducible evidence.
//
//	go run ./cmd/wml-showcase
//	go run ./cmd/wml-showcase --only rollback-drill,snapshot-integrity
//	go run ./cmd/wml-showcase --list
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	wmlupdate "github.com/yxxbc/wmlUpdate"
	"github.com/yxxbc/wmlUpdate/internal/lab"
	"github.com/yxxbc/wmlUpdate/internal/manifest"
)

var errSkip = errors.New("skipped")

type catalog struct {
	SchemaVersion int            `json:"schema_version"`
	Title         string         `json:"title"`
	Updated       string         `json:"updated"`
	VersionLine   string         `json:"version_line,omitempty"`
	Results       string         `json:"results,omitempty"`
	Scenarios     []scenarioSpec `json:"scenarios"`
}

type scenarioSpec struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Summary  string   `json:"summary"`
	Language string   `json:"language"`
	Surface  string   `json:"surface"`
	Status   string   `json:"status"`
	Proves   []string `json:"proves"`
	Files    []string `json:"files"`
	Command  string   `json:"command"`
}

type resultsFile struct {
	SchemaVersion int        `json:"schema_version"`
	Showcase      string     `json:"showcase"`
	GeneratedAt   string     `json:"generated_at"`
	Platform      string     `json:"platform"`
	GoVersion     string     `json:"go_version"`
	Passed        int        `json:"passed"`
	Failed        int        `json:"failed"`
	Skipped       int        `json:"skipped"`
	Scenarios     []evidence `json:"scenarios"`
}

type evidence struct {
	ID         string         `json:"id"`
	Title      string         `json:"title"`
	Summary    string         `json:"summary"`
	Language   string         `json:"language"`
	Surface    string         `json:"surface"`
	Command    string         `json:"command"`
	Status     string         `json:"status"`
	DurationMS int64          `json:"duration_ms"`
	Verified   []string       `json:"verified,omitempty"`
	Output     []string       `json:"output,omitempty"`
	Observed   map[string]any `json:"observed,omitempty"`
	Error      string         `json:"error,omitempty"`
}

type outcome struct {
	verified []string
	output   []string
	observed map[string]any
}

type showcaseEnv struct {
	ws         *lab.Workspace
	moduleRoot string
	goHost     string
}

func main() {
	var (
		only    string
		outPath string
		keep    bool
		quick   bool
		list    bool
		noWrite bool
	)
	flag.StringVar(&only, "only", "", "comma-separated scenario ids")
	flag.StringVar(&outPath, "out", "", "results JSON path (default: catalog results path)")
	flag.BoolVar(&keep, "keep", false, "keep the temporary workspace")
	flag.BoolVar(&quick, "quick", false, "pass quick mode to the shared lab workspace")
	flag.BoolVar(&list, "list", false, "list scenario ids and exit")
	flag.BoolVar(&noWrite, "no-write", false, "do not write the results file")
	flag.Parse()

	moduleRoot, err := findModuleRoot()
	if err != nil {
		fatal(err)
	}
	catPath := filepath.Join(moduleRoot, "showcase", "catalog.json")
	cat, err := loadCatalog(catPath, moduleRoot)
	if err != nil {
		fatal(err)
	}
	if list {
		for _, spec := range cat.Scenarios {
			fmt.Printf("%-30s %s\n", spec.ID, spec.Title)
		}
		return
	}
	selected, err := selectScenarios(cat, only)
	if err != nil {
		fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ws, err := lab.NewWorkspace(ctx, lab.Options{Keep: keep, Quick: quick})
	if err != nil {
		fatal(err)
	}
	defer ws.Close()

	env := &showcaseEnv{ws: ws, moduleRoot: moduleRoot}
	if _, err := os.Stat(filepath.Join(moduleRoot, "showcase", "hosts", "go")); err == nil {
		buildCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		host := filepath.Join(ws.Root, "bin", "showcase-go")
		if runtime.GOOS == "windows" {
			host += ".exe"
		}
		cmd := exec.CommandContext(buildCtx, "go", "build", "-trimpath", "-o", host, "./showcase/hosts/go")
		cmd.Dir = moduleRoot
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if data, err := cmd.CombinedOutput(); err != nil {
			cancel()
			fatal(fmt.Errorf("build Go showcase host: %w\n%s", err, data))
		}
		cancel()
		env.goHost = host
	}

	res := resultsFile{
		SchemaVersion: 1,
		Showcase:      cat.Title,
		GeneratedAt:   time.Now().UTC().Format(time.RFC3339),
		Platform:      runtime.GOOS + "/" + runtime.GOARCH,
		GoVersion:     runtime.Version(),
	}
	for _, spec := range selected {
		fmt.Fprintf(os.Stderr, "[showcase] %s ...\n", spec.ID)
		started := time.Now()
		ev := evidence{
			ID: spec.ID, Title: spec.Title, Summary: spec.Summary,
			Language: spec.Language, Surface: spec.Surface, Command: spec.Command,
		}
		if spec.Status == "planned" {
			ev.Status = "skipped"
			ev.Error = "planned scenario; no runner implemented"
			res.Skipped++
			res.Scenarios = append(res.Scenarios, ev)
			fmt.Fprintf(os.Stderr, "[showcase] %s skipped (planned)\n", spec.ID)
			continue
		}
		runner := showcaseRunners[spec.ID]
		var out outcome
		err := runScenario(ctx, runner, env, &out)
		ev.DurationMS = time.Since(started).Milliseconds()
		switch {
		case err == nil:
			ev.Status = "verified"
			res.Passed++
		case errors.Is(err, errSkip):
			ev.Status = "skipped"
			ev.Error = strings.TrimPrefix(err.Error(), errSkip.Error()+": ")
			res.Skipped++
		default:
			ev.Status = "failed"
			ev.Error = err.Error()
			res.Failed++
		}
		ev.Verified = out.verified
		ev.Output = out.output
		ev.Observed = out.observed
		res.Scenarios = append(res.Scenarios, ev)
		fmt.Fprintf(os.Stderr, "[showcase] %s %s (%dms)\n", spec.ID, ev.Status, ev.DurationMS)
	}
	if !noWrite {
		target := outPath
		if target == "" {
			target = filepath.Join(moduleRoot, cat.Results)
		} else if !filepath.IsAbs(target) {
			if abs, err := filepath.Abs(target); err == nil {
				target = abs
			}
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			fatal(err)
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			fatal(err)
		}
		if err := os.WriteFile(target, buf.Bytes(), 0o644); err != nil {
			fatal(err)
		}
		fmt.Printf("results: %s\n", target)
	}
	fmt.Printf("showcase: %d verified, %d failed, %d skipped\n", res.Passed, res.Failed, res.Skipped)
	for _, ev := range res.Scenarios {
		line := fmt.Sprintf("%-8s %-30s %5dms", strings.ToUpper(ev.Status), ev.ID, ev.DurationMS)
		if ev.Error != "" {
			line += "  " + ev.Error
		}
		fmt.Println(line)
	}
	if res.Failed > 0 {
		os.Exit(1)
	}
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "wml-showcase: %v\n", err)
	os.Exit(2)
}

func findModuleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("cannot locate go.mod; run from the repository")
		}
		dir = parent
	}
}

func loadCatalog(path, moduleRoot string) (*catalog, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read showcase catalog: %w", err)
	}
	var cat catalog
	if err := json.Unmarshal(data, &cat); err != nil {
		return nil, fmt.Errorf("parse showcase catalog: %w", err)
	}
	if cat.SchemaVersion != 1 {
		return nil, fmt.Errorf("showcase schema_version=%d, want 1", cat.SchemaVersion)
	}
	if strings.TrimSpace(cat.Title) == "" || len(cat.Scenarios) == 0 {
		return nil, errors.New("showcase catalog is missing a title or scenarios")
	}
	seen := map[string]bool{}
	for i, spec := range cat.Scenarios {
		if spec.ID == "" || seen[spec.ID] {
			return nil, fmt.Errorf("scenario %d has an empty or duplicate id %q", i, spec.ID)
		}
		seen[spec.ID] = true
		if spec.Title == "" || spec.Summary == "" || spec.Command == "" {
			return nil, fmt.Errorf("scenario %q is missing title, summary or command", spec.ID)
		}
		if spec.Status != "verified" && spec.Status != "planned" {
			return nil, fmt.Errorf("scenario %q has invalid status %q", spec.ID, spec.Status)
		}
		if _, ok := showcaseRunners[spec.ID]; !ok && spec.Status == "verified" {
			return nil, fmt.Errorf("scenario %q is marked verified but has no runner", spec.ID)
		}
		if len(spec.Files) == 0 {
			return nil, fmt.Errorf("scenario %q does not list repository files", spec.ID)
		}
		for _, f := range spec.Files {
			clean := filepath.Clean(f)
			if filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
				return nil, fmt.Errorf("scenario %q file %q escapes the repository", spec.ID, f)
			}
			if _, err := os.Stat(filepath.Join(moduleRoot, clean)); err != nil {
				return nil, fmt.Errorf("scenario %q file %q: %w", spec.ID, f, err)
			}
		}
	}
	for id := range showcaseRunners {
		if !seen[id] {
			return nil, fmt.Errorf("runner %q is not listed in showcase/catalog.json", id)
		}
	}
	return &cat, nil
}

func selectScenarios(cat *catalog, only string) ([]scenarioSpec, error) {
	if strings.TrimSpace(only) == "" {
		return cat.Scenarios, nil
	}
	want := map[string]bool{}
	for _, id := range strings.Split(only, ",") {
		id = strings.TrimSpace(id)
		if id != "" {
			want[id] = true
		}
	}
	var out []scenarioSpec
	for _, spec := range cat.Scenarios {
		if want[spec.ID] {
			out = append(out, spec)
			delete(want, spec.ID)
		}
	}
	if len(want) > 0 {
		var unknown []string
		for id := range want {
			unknown = append(unknown, id)
		}
		sort.Strings(unknown)
		return nil, fmt.Errorf("unknown scenario(s): %s", strings.Join(unknown, ", "))
	}
	return out, nil
}

func runScenario(ctx context.Context, fn func(context.Context, *showcaseEnv) (outcome, error), env *showcaseEnv, out *outcome) (err error) {
	caseCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	env.ws.Server.ResetChaos()
	defer env.ws.Server.ResetChaos()
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("panic: %v", rec)
		}
	}()
	o, err := fn(caseCtx, env)
	*out = o
	return err
}

type installFixture struct {
	id       string
	target   string
	stateDir string
	cfg      string
}

func newInstallFixture(ctx context.Context, env *showcaseEnv, id string, seedVersion string) (*installFixture, error) {
	dir := filepath.Join(env.ws.Root, "showcase", id)
	if err := lab.FreshDir(dir); err != nil {
		return nil, err
	}
	f := &installFixture{
		id:       id,
		target:   filepath.Join(dir, "app", "current"),
		stateDir: filepath.Join(dir, "state"),
	}
	cfg, err := env.ws.WriteConfig(lab.ConfigParams{
		Name:           "showcase-" + id,
		InstallType:    "directory",
		Target:         f.target,
		StateDir:       f.stateDir,
		CurrentVersion: seedVersion,
		Retries:        1,
	})
	if err != nil {
		return nil, err
	}
	f.cfg = cfg
	if seedVersion != "" {
		if err := lab.SeedDirectory(f.target, seedVersion); err != nil {
			return nil, err
		}
	}
	return f, nil
}

func publishDirectory(ws *lab.Workspace, version string) error {
	return ws.PublishDirectory(version, lab.VersionFiles(version))
}

func verifyInstalled(ws *lab.Workspace, f *installFixture, wantVersion string, wantBackups int) (map[string]any, error) {
	if err := lab.CheckInstalled(f.target, "directory", wantVersion); err != nil {
		return nil, err
	}
	st, err := ws.ReadState(f.stateDir)
	if err != nil {
		return nil, err
	}
	if st.Pending != nil {
		return nil, fmt.Errorf("pending transaction remains after scenario")
	}
	if st.InstalledVersion != wantVersion {
		return nil, fmt.Errorf("state installed_version=%q, want %q", st.InstalledVersion, wantVersion)
	}
	if len(st.Backups) != wantBackups {
		return nil, fmt.Errorf("state backups=%d, want %d", len(st.Backups), wantBackups)
	}
	for _, b := range st.Backups {
		if _, err := os.Stat(b.Path); err != nil {
			return nil, fmt.Errorf("recorded backup missing: %w", err)
		}
	}
	stages, err := lab.LeftoverStages(f.target)
	if err != nil {
		return nil, err
	}
	if len(stages) != 0 {
		return nil, fmt.Errorf("staging directories remain: %v", stages)
	}
	backups, err := lab.BackupDirs(f.target)
	if err != nil {
		return nil, err
	}
	if len(backups) != wantBackups {
		return nil, fmt.Errorf("on-disk backup dirs=%d, want %d (%v)", len(backups), wantBackups, backups)
	}
	m, err := currentManifest(ws)
	if err != nil {
		return nil, err
	}
	if len(m.Assets) == 0 {
		return nil, errors.New("manifest has no assets")
	}
	return map[string]any{
		"release":         wantVersion,
		"backups":         len(st.Backups),
		"artifact_name":   m.Assets[0].Name,
		"artifact_sha256": m.Assets[0].SHA256,
		"artifact_size":   m.Assets[0].Size,
	}, nil
}

func currentManifest(ws *lab.Workspace) (*manifest.Manifest, error) {
	data, err := os.ReadFile(filepath.Join(ws.FeedDir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	return manifest.Parse(data)
}

func runCommand(ctx context.Context, name string, args []string, dir string, env []string) ([]string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	data, err := cmd.CombinedOutput()
	lines := nonEmptyLines(string(data))
	if err != nil {
		return lines, fmt.Errorf("%s %s failed: %w: %s", name, strings.Join(args, " "), err, strings.Join(lines, " | "))
	}
	return lines, nil
}

func nonEmptyLines(text string) []string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func scenarioGoHost(ctx context.Context, env *showcaseEnv) (outcome, error) {
	if env.goHost == "" {
		return outcome{}, fmt.Errorf("%w: Go showcase host binary was not built", errSkip)
	}
	f, err := newInstallFixture(ctx, env, "go-host-directory-update", "1.0.0")
	if err != nil {
		return outcome{}, err
	}
	if err := publishDirectory(env.ws, "2.0.0"); err != nil {
		return outcome{}, err
	}
	lines, err := runCommand(ctx, env.goHost, []string{"--config", f.cfg, "--current-version", "1.0.0"}, env.moduleRoot, nil)
	if err != nil {
		return outcome{output: lines}, err
	}
	observed, err := verifyInstalled(env.ws, f, "2.0.0", 1)
	if err != nil {
		return outcome{output: lines}, err
	}
	return outcome{
		verified: []string{
			"Check selected the signed 2.0.0 release",
			"Apply installed 2.0.0 into a directory target",
			"state records 2.0.0 with one retained 1.0.0 backup",
		},
		output:   lines,
		observed: observed,
	}, nil
}

func scenarioPythonHost(ctx context.Context, env *showcaseEnv) (outcome, error) {
	interp := findInterpreter("python3", "python")
	if interp == "" {
		return outcome{}, fmt.Errorf("%w: python3/python not installed", errSkip)
	}
	f, err := newInstallFixture(ctx, env, "python-sidecar-self-update", "1.0.0")
	if err != nil {
		return outcome{}, err
	}
	if err := publishDirectory(env.ws, "2.0.0"); err != nil {
		return outcome{}, err
	}
	lines, err := runCommand(ctx, interp,
		[]string{"showcase/hosts/python/app.py", "--config", f.cfg, "--current-version", "1.0.0"},
		env.moduleRoot, []string{"WML_UPDATE_BIN=" + env.ws.Binary})
	if err != nil {
		return outcome{output: lines}, err
	}
	observed, err := verifyInstalled(env.ws, f, "2.0.0", 1)
	if err != nil {
		return outcome{output: lines}, err
	}
	return outcome{
		verified: []string{
			"Python adapter streamed NDJSON events from the real CLI",
			"the signed artifact was verified and installed",
			"host code stayed a thin wrapper around Check and Apply",
		},
		output:   append([]string{"$ " + interp + " showcase/hosts/python/app.py"}, lines...),
		observed: observed,
	}, nil
}

func scenarioNodeHost(ctx context.Context, env *showcaseEnv) (outcome, error) {
	interp := findInterpreter("node")
	if interp == "" {
		return outcome{}, fmt.Errorf("%w: node not installed", errSkip)
	}
	f, err := newInstallFixture(ctx, env, "node-sidecar-self-update", "1.0.0")
	if err != nil {
		return outcome{}, err
	}
	if err := publishDirectory(env.ws, "2.0.0"); err != nil {
		return outcome{}, err
	}
	lines, err := runCommand(ctx, interp,
		[]string{"showcase/hosts/node/app.mjs", "--config", f.cfg, "--current-version", "1.0.0"},
		env.moduleRoot, []string{"WML_UPDATE_BIN=" + env.ws.Binary})
	if err != nil {
		return outcome{output: lines}, err
	}
	observed, err := verifyInstalled(env.ws, f, "2.0.0", 1)
	if err != nil {
		return outcome{output: lines}, err
	}
	return outcome{
		verified: []string{
			"Node.js adapter parsed NDJSON line by line",
			"the sidecar verified and installed the signed artifact",
			"the host saw the terminal result through a typed API",
		},
		output:   append([]string{"$ " + interp + " showcase/hosts/node/app.mjs"}, lines...),
		observed: observed,
	}, nil
}

func scenarioRollbackDrill(ctx context.Context, env *showcaseEnv) (outcome, error) {
	f, err := newInstallFixture(ctx, env, "rollback-drill", "1.0.0")
	if err != nil {
		return outcome{}, err
	}
	if err := publishDirectory(env.ws, "2.0.0"); err != nil {
		return outcome{}, err
	}
	up := env.ws.RunCLI(ctx, f.cfg, nil, "update", "--current-version", "1.0.0")
	if up.ExitCode != 0 {
		return outcome{}, fmt.Errorf("update failed: exit %d %+v", up.ExitCode, up.Error)
	}
	if status, _ := up.Result["status"].(string); status != "updated" {
		return outcome{}, fmt.Errorf("update status=%q", status)
	}
	if _, err := verifyInstalled(env.ws, f, "2.0.0", 1); err != nil {
		return outcome{}, err
	}
	rb := env.ws.RunCLI(ctx, f.cfg, nil, "rollback")
	if rb.ExitCode != 0 {
		return outcome{}, fmt.Errorf("rollback failed: exit %d %+v", rb.ExitCode, rb.Error)
	}
	if status, _ := rb.Result["status"].(string); status != "rolled_back" {
		return outcome{}, fmt.Errorf("rollback status=%q", status)
	}
	observed, err := verifyInstalled(env.ws, f, "1.0.0", 0)
	if err != nil {
		return outcome{}, err
	}
	observed["updated_version"] = up.Result["current_version"]
	observed["rolled_back_version"] = rb.Result["current_version"]
	return outcome{
		verified: []string{
			"update installed 2.0.0 and retained a 1.0.0 backup",
			"rollback restored the 1.0.0 directory tree",
			"state records 1.0.0 with no remaining backup",
		},
		output: []string{
			fmt.Sprintf("update: %v -> %v (%v)", up.Result["previous_version"], up.Result["current_version"], up.Result["status"]),
			fmt.Sprintf("rollback: %v -> %v (%v)", rb.Result["previous_version"], rb.Result["current_version"], rb.Result["status"]),
			"installed content: 1.0.0",
		},
		observed: observed,
	}, nil
}

func scenarioSnapshotIntegrity(ctx context.Context, env *showcaseEnv) (outcome, error) {
	f, err := newInstallFixture(ctx, env, "snapshot-integrity", "1.0.0")
	if err != nil {
		return outcome{}, err
	}
	if err := publishDirectory(env.ws, "2.0.0"); err != nil {
		return outcome{}, err
	}
	u, err := wmlupdate.New(wmlupdate.Options{ConfigPath: f.cfg, CurrentVersion: "1.0.0"})
	if err != nil {
		return outcome{}, err
	}
	defer u.Close()
	update, err := u.Check(ctx)
	if err != nil {
		return outcome{}, err
	}
	if !update.Available || update.Version != "2.0.0" {
		return outcome{}, fmt.Errorf("unexpected Check result: %+v", update)
	}
	if err := publishDirectory(env.ws, "3.0.0"); err != nil {
		return outcome{}, err
	}
	v3Before := env.ws.Server.Count("/app-3.0.0.zip")
	res, err := u.Apply(ctx, update, wmlupdate.ApplyOptions{})
	if err != nil {
		return outcome{}, fmt.Errorf("Apply failed: [%s] %w", wmlupdate.Code(err), err)
	}
	if res.Status != wmlupdate.StatusUpdated || res.Version != "2.0.0" {
		return outcome{}, fmt.Errorf("unexpected Apply result: %+v", res)
	}
	observed, err := verifyInstalled(env.ws, f, "2.0.0", 1)
	if err != nil {
		return outcome{}, err
	}
	v3Fetches := env.ws.Server.Count("/app-3.0.0.zip") - v3Before
	if v3Fetches != 0 {
		return outcome{}, fmt.Errorf("3.0.0 artifact downloaded %d time(s)", v3Fetches)
	}
	observed["v3_artifact_fetches"] = v3Fetches
	return outcome{
		verified: []string{
			"Check captured 2.0.0 before the feed changed",
			"the manifest was replaced with 3.0.0 in the meantime",
			"Apply installed the original 2.0.0 snapshot without fetching 3.0.0",
		},
		output: []string{
			"check: 1.0.0 -> 2.0.0 (update_available)",
			"feed replaced with 3.0.0 after check",
			fmt.Sprintf("apply: %s -> %s (%s)", res.PreviousVersion, res.Version, res.Status),
			"3.0.0 artifact requests: 0",
			"installed content: 2.0.0",
		},
		observed: observed,
	}, nil
}

func scenarioHTTPJob(ctx context.Context, env *showcaseEnv) (outcome, error) {
	f, err := newInstallFixture(ctx, env, "http-api-update-job", "1.0.0")
	if err != nil {
		return outcome{}, err
	}
	if err := publishDirectory(env.ws, "2.0.0"); err != nil {
		return outcome{}, err
	}
	baseURL, token, stop, err := startServe(ctx, env.ws, f.cfg)
	if err != nil {
		return outcome{}, err
	}
	defer stop()
	client := &http.Client{Timeout: 30 * time.Second}

	code, checked, err := apiJSON(client, http.MethodPost, baseURL+"/v1/check", token, map[string]any{"current_version": "1.0.0"})
	if err != nil {
		return outcome{}, err
	}
	if code != http.StatusOK {
		return outcome{}, fmt.Errorf("check HTTP %d: %v", code, checked)
	}
	status, _ := checked["status"].(string)
	if status != "update_available" {
		return outcome{}, fmt.Errorf("check status=%q", status)
	}
	code, job, err := apiJSON(client, http.MethodPost, baseURL+"/v1/update", token, map[string]any{"current_version": "1.0.0"})
	if err != nil {
		return outcome{}, err
	}
	if code != http.StatusAccepted {
		return outcome{}, fmt.Errorf("update HTTP %d: %v", code, job)
	}
	jobID, _ := job["id"].(string)
	if jobID == "" {
		return outcome{}, fmt.Errorf("update job has no id: %v", job)
	}
	eventCount, terminalType, err := readSSE(ctx, client, baseURL+"/v1/jobs/"+jobID+"/events", token)
	if err != nil {
		return outcome{}, err
	}
	if terminalType != "result" {
		return outcome{}, fmt.Errorf("SSE terminal event type=%q, want result", terminalType)
	}
	var snapshot map[string]any
	deadline := time.Now().Add(30 * time.Second)
	for {
		_, snap, err := apiJSON(client, http.MethodGet, baseURL+"/v1/jobs/"+jobID, token, nil)
		if err != nil {
			return outcome{}, err
		}
		snapshot = snap
		if jobStatus, _ := snap["status"].(string); jobStatus != "running" {
			break
		}
		if time.Now().After(deadline) {
			return outcome{}, errors.New("timed out waiting for update job")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if jobStatus, _ := snapshot["status"].(string); jobStatus != "succeeded" {
		return outcome{}, fmt.Errorf("job status=%q: %v", jobStatus, snapshot["error"])
	}
	result, _ := snapshot["result"].(map[string]any)
	if resultStatus, _ := result["status"].(string); resultStatus != "updated" {
		return outcome{}, fmt.Errorf("job result status=%q", resultStatus)
	}
	observed, err := verifyInstalled(env.ws, f, "2.0.0", 1)
	if err != nil {
		return outcome{}, err
	}
	observed["job_id"] = jobID
	observed["sse_events"] = eventCount
	return outcome{
		verified: []string{
			"serve emitted a ready line with a generated token",
			"POST /v1/update returned 202 with a job id",
			fmt.Sprintf("SSE delivered %d events with a terminal result", eventCount),
			"GET /v1/jobs/{id} reported succeeded with the updated result",
		},
		output: []string{
			fmt.Sprintf("POST /v1/check -> 200 %s", status),
			fmt.Sprintf("POST /v1/update -> 202 job %s", jobID),
			fmt.Sprintf("GET /v1/jobs/%s/events -> %d events, terminal %s", jobID, eventCount, terminalType),
			fmt.Sprintf("GET /v1/jobs/%s -> %v (%v -> %v)", jobID, snapshot["status"], result["previous_version"], result["current_version"]),
			"installed content: 2.0.0",
		},
		observed: observed,
	}, nil
}

func startServe(ctx context.Context, ws *lab.Workspace, cfg string) (baseURL, token string, stop func(), err error) {
	cmd := exec.CommandContext(ctx, ws.Binary, "--config", cfg, "--json", "serve")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", "", nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return "", "", nil, err
	}
	ready := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if strings.HasPrefix(line, "{") {
				ready <- line
				return
			}
		}
		if err := scanner.Err(); err != nil {
			errCh <- err
			return
		}
		errCh <- errors.New("serve stdout closed before the ready line")
	}()
	var stopOnce bool
	stop = func() {
		if stopOnce {
			return
		}
		stopOnce = true
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}
	select {
	case line := <-ready:
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			stop()
			return "", "", nil, fmt.Errorf("parse ready line: %w", err)
		}
		if typ, _ := obj["type"].(string); typ != "ready" {
			stop()
			return "", "", nil, fmt.Errorf("unexpected first serve event %q", typ)
		}
		baseURL, _ = obj["url"].(string)
		token, _ = obj["token"].(string)
		if baseURL == "" || token == "" {
			stop()
			return "", "", nil, errors.New("serve ready line is missing url or token")
		}
		return baseURL, token, stop, nil
	case err := <-errCh:
		stop()
		return "", "", nil, fmt.Errorf("serve did not become ready: %w (stderr: %s)", err, strings.TrimSpace(stderr.String()))
	case <-time.After(15 * time.Second):
		stop()
		return "", "", nil, errors.New("timed out waiting for serve ready line")
	case <-ctx.Done():
		stop()
		return "", "", nil, ctx.Err()
	}
}

func apiJSON(client *http.Client, method, url, token string, payload any) (int, map[string]any, error) {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	obj := map[string]any{}
	if len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, &obj); err != nil {
			return resp.StatusCode, nil, err
		}
	}
	if resp.StatusCode >= 400 {
		return resp.StatusCode, obj, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return resp.StatusCode, obj, nil
}

func readSSE(ctx context.Context, client *http.Client, url, token string) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return 0, "", fmt.Errorf("SSE HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	count := 0
	terminal := ""
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		var ev map[string]any
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			continue
		}
		count++
		if typ, _ := ev["type"].(string); typ == "result" || typ == "error" {
			terminal = typ
		}
	}
	if err := scanner.Err(); err != nil {
		return count, terminal, err
	}
	if count == 0 {
		return 0, "", errors.New("SSE stream produced no events")
	}
	return count, terminal, nil
}

func findInterpreter(candidates ...string) string {
	for _, candidate := range candidates {
		if path, err := exec.LookPath(candidate); err == nil {
			return path
		}
	}
	return ""
}

var showcaseRunners = map[string]func(context.Context, *showcaseEnv) (outcome, error){
	"go-host-directory-update":   scenarioGoHost,
	"python-sidecar-self-update": scenarioPythonHost,
	"node-sidecar-self-update":   scenarioNodeHost,
	"rollback-drill":             scenarioRollbackDrill,
	"snapshot-integrity":         scenarioSnapshotIntegrity,
	"http-api-update-job":        scenarioHTTPJob,
}
