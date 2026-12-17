package lab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/manifest"
	"github.com/yxxbc/wmlUpdate/internal/publish"
	"github.com/yxxbc/wmlUpdate/internal/sign"
	"github.com/yxxbc/wmlUpdate/internal/state"
)

// Workspace owns a temporary lab directory, a signed feed, a loopback server
// and the wmlab-tagged CLI binary.
type Workspace struct {
	Root          string
	ModuleRoot    string
	Binary        string
	AppID         string
	KeyDir        string
	PrivateKey    string
	PublicKeyFile string
	FeedDir       string
	Server        *ChaosServer

	opts       Options
	keep       bool
	normalOnce string
}

// NewWorkspace creates a workspace. It builds the CLI with -tags wmlab unless
// Options.Binary is supplied.
func NewWorkspace(ctx context.Context, opts Options) (*Workspace, error) {
	moduleRoot, err := findModuleRoot()
	if err != nil {
		return nil, err
	}
	var root string
	autoRemoved := true
	if opts.WorkDir != "" {
		root = opts.WorkDir
		autoRemoved = false
		if err := os.MkdirAll(root, 0o755); err != nil {
			return nil, fmt.Errorf("create lab work dir: %w", err)
		}
	} else {
		root, err = os.MkdirTemp("", "wml-lab-*")
		if err != nil {
			return nil, fmt.Errorf("create lab work dir: %w", err)
		}
	}
	ws := &Workspace{
		Root:       root,
		ModuleRoot: moduleRoot,
		AppID:      "com.wml.lab.app",
		KeyDir:     filepath.Join(root, "keys"),
		FeedDir:    filepath.Join(root, "feed"),
		opts:       opts,
		keep:       opts.Keep || !autoRemoved,
	}
	for _, dir := range []string{ws.KeyDir, ws.FeedDir, filepath.Join(root, "bin"), filepath.Join(root, "configs")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			ws.Close()
			return nil, err
		}
	}
	ws.PrivateKey = filepath.Join(ws.KeyDir, "signing-key.pem")
	ws.PublicKeyFile = filepath.Join(ws.KeyDir, "signing-key.pub.pem")
	priv, pub, err := sign.Generate()
	if err != nil {
		ws.Close()
		return nil, err
	}
	privPEM, err := sign.EncodePrivatePEM(priv)
	if err != nil {
		ws.Close()
		return nil, err
	}
	pubPEM, err := sign.EncodePublicPEM(pub)
	if err != nil {
		ws.Close()
		return nil, err
	}
	if err := os.WriteFile(ws.PrivateKey, privPEM, 0o600); err != nil {
		ws.Close()
		return nil, err
	}
	if err := os.WriteFile(ws.PublicKeyFile, pubPEM, 0o644); err != nil {
		ws.Close()
		return nil, err
	}
	ws.Server = NewChaosServer(ws.FeedDir)
	if opts.Binary != "" {
		ws.Binary = opts.Binary
	} else {
		ws.Binary = filepath.Join(root, "bin", binaryName("wml-update"))
		if err := ws.buildBinary(ctx, ws.Binary, true); err != nil {
			ws.Close()
			return nil, err
		}
	}
	return ws, nil
}

// Close stops the server and removes the temporary workspace unless kept.
func (w *Workspace) Close() {
	if w == nil {
		return
	}
	if w.Server != nil {
		w.Server.Close()
		w.Server = nil
	}
	if !w.keep && w.Root != "" {
		_ = os.RemoveAll(w.Root)
	}
}

func binaryName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func findModuleRoot() (string, error) {
	var start []string
	if wd, err := os.Getwd(); err == nil {
		start = append(start, wd)
	}
	if _, file, _, ok := runtime.Caller(0); ok {
		start = append(start, filepath.Dir(file))
	}
	for _, dir := range start {
		for {
			if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
				return dir, nil
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return "", errors.New("cannot locate go.mod; run from the repository")
}

func (w *Workspace) buildBinary(ctx context.Context, out string, wmlab bool) error {
	args := []string{"build", "-trimpath", "-o", out}
	if wmlab {
		args = append(args, "-tags", "wmlab")
	}
	args = append(args, "./cmd/wml-update")
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = w.ModuleRoot
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if data, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build CLI (%v): %w\n%s", args, err, data)
	}
	return nil
}

// NormalBinary builds an untagged CLI to prove the lab sync hook is absent
// from production binaries.
func (w *Workspace) NormalBinary(ctx context.Context) (string, error) {
	if w.normalOnce != "" {
		return w.normalOnce, nil
	}
	out := filepath.Join(w.Root, "bin", binaryName("wml-update-release"))
	if err := w.buildBinary(ctx, out, false); err != nil {
		return "", err
	}
	w.normalOnce = out
	return out, nil
}

// VersionFiles returns the directory-install payload for a version.
func VersionFiles(version string) map[string]string {
	return map[string]string{
		"VERSION":         version + "\n",
		"app":             "app " + version + "\n",
		"data/config.txt": "preserved\n",
	}
}

// FileVersionContent returns the single-file install payload for a version.
func FileVersionContent(version string) string {
	return "file " + version + "\n"
}

// PublishDirectory publishes a signed static release with a directory archive.
func (w *Workspace) PublishDirectory(version string, files map[string]string) error {
	if len(files) == 0 {
		files = VersionFiles(version)
	}
	buildDir := filepath.Join(w.Root, "build", "dir-"+version)
	if err := os.RemoveAll(buildDir); err != nil {
		return err
	}
	for name, content := range files {
		clean := filepath.Clean(name)
		if clean == "." || clean == ".." || filepath.IsAbs(clean) || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return fmt.Errorf("invalid version file %q", name)
		}
		path := filepath.Join(buildDir, clean)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if clean == "app" {
			mode = 0o755
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			return err
		}
	}
	spec := publish.Spec{
		AppID:   w.AppID,
		Version: version,
		Channel: "stable",
		Notes:   "WML lab release " + version,
		Assets: []publish.AssetSpec{{
			Dir:    buildDir,
			URL:    "app-" + version + ".zip",
			OS:     runtime.GOOS,
			Arch:   runtime.GOARCH,
			Format: "zip",
		}},
	}
	return w.publishSpec("dir-"+version, spec)
}

// PublishFile publishes a signed static release for install.type=file.
func (w *Workspace) PublishFile(version, content string) error {
	buildDir := filepath.Join(w.Root, "build", "file-"+version)
	if err := os.RemoveAll(buildDir); err != nil {
		return err
	}
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		return err
	}
	name := "app-" + version + ".bin"
	path := filepath.Join(buildDir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return err
	}
	spec := publish.Spec{
		AppID:   w.AppID,
		Version: version,
		Channel: "stable",
		Notes:   "WML lab file release " + version,
		Assets: []publish.AssetSpec{{
			Path:   path,
			URL:    name,
			OS:     runtime.GOOS,
			Arch:   runtime.GOARCH,
			Format: "raw",
		}},
	}
	return w.publishSpec("file-"+version, spec)
}

func (w *Workspace) publishSpec(tag string, spec publish.Spec) error {
	specDir := filepath.Join(w.Root, "specs")
	if err := os.MkdirAll(specDir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return err
	}
	specPath := filepath.Join(specDir, tag+".json")
	if err := os.WriteFile(specPath, append(data, '\n'), 0o644); err != nil {
		return err
	}
	_, err = publish.Publish(specPath, publish.Options{
		OutDir:       w.FeedDir,
		SigningKey:   w.PrivateKey,
		ManifestName: "manifest.json",
	})
	return err
}

// MutateManifest rewrites and re-signs the active manifest. It is used to
// construct otherwise valid feeds with deliberately wrong hashes.
func (w *Workspace) MutateManifest(fn func(*manifest.Manifest)) error {
	manifestPath := filepath.Join(w.FeedDir, "manifest.json")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return err
	}
	m, err := manifest.Parse(data)
	if err != nil {
		return err
	}
	fn(m)
	raw, err := manifest.Marshal(m)
	if err != nil {
		return err
	}
	priv, err := sign.LoadPrivateKey(w.PrivateKey)
	if err != nil {
		return err
	}
	sig := sign.Sign(priv, raw)
	if err := atomicWrite(manifestPath, raw, 0o644); err != nil {
		return err
	}
	return atomicWrite(manifestPath+".sig", []byte(sig+"\n"), 0o644)
}

// TamperManifest changes manifest.json without re-signing it.
func (w *Workspace) TamperManifest() error {
	path := filepath.Join(w.FeedDir, "manifest.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	data = bytes.Replace(data, []byte(`"version":`), []byte(`"version": `), 1)
	return atomicWrite(path, append(data, ' '), 0o644)
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".lab-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// ConfigParams describes an updater.json generated for a lab scenario.
type ConfigParams struct {
	Name           string
	InstallType    string
	Target         string
	StateDir       string
	CurrentVersion string
	ManifestPath   string
	AssetMatch     string
	AssetFormat    string
	KeepBackups    int
	Retries        int
}

type fileConfig struct {
	SchemaVersion  int             `json:"schema_version"`
	AppID          string          `json:"app_id"`
	Channel        string          `json:"channel"`
	CurrentVersion string          `json:"current_version,omitempty"`
	Source         fileSource      `json:"source"`
	AssetRules     []fileAssetRule `json:"asset_rules,omitempty"`
	Install        fileInstall     `json:"install"`
	StateDir       string          `json:"state_dir"`
	Security       fileSecurity    `json:"security"`
	Download       fileDownload    `json:"download,omitempty"`
}

type fileSource struct {
	Type        string `json:"type"`
	ManifestURL string `json:"manifest_url"`
}

type fileAssetRule struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Match  string `json:"match"`
	Format string `json:"format"`
}

type fileInstall struct {
	Type        string `json:"type"`
	Path        string `json:"path"`
	KeepBackups int    `json:"keep_backups"`
}

type fileSecurity struct {
	PublicKeyFile string `json:"public_key_file"`
}

type fileDownload struct {
	Timeout      string `json:"timeout"`
	Retries      int    `json:"retries"`
	StallTimeout string `json:"stall_timeout"`
}

// WriteConfig writes updater.json for the scenario and returns its path.
func (w *Workspace) WriteConfig(p ConfigParams) (string, error) {
	if p.Name == "" {
		return "", errors.New("config name is required")
	}
	if p.InstallType == "" {
		p.InstallType = "directory"
	}
	if p.ManifestPath == "" {
		p.ManifestPath = "manifest.json"
	}
	if p.AssetMatch == "" || p.AssetFormat == "" {
		if p.InstallType == "file" {
			p.AssetMatch = "app-*.bin"
			p.AssetFormat = "raw"
		} else {
			p.AssetMatch = "app-*.zip"
			p.AssetFormat = "zip"
		}
	}
	if p.KeepBackups == 0 {
		p.KeepBackups = 1
	}
	if p.Retries == 0 {
		p.Retries = 2
	}
	if p.StateDir == "" {
		p.StateDir = filepath.Join(w.Root, "state", p.Name)
	}
	cfg := fileConfig{
		SchemaVersion:  1,
		AppID:          w.AppID,
		Channel:        "stable",
		CurrentVersion: p.CurrentVersion,
		Source: fileSource{
			Type:        "static",
			ManifestURL: w.Server.URL() + "/" + strings.TrimPrefix(p.ManifestPath, "/"),
		},
		AssetRules: []fileAssetRule{{
			OS:     runtime.GOOS,
			Arch:   runtime.GOARCH,
			Match:  p.AssetMatch,
			Format: p.AssetFormat,
		}},
		Install: fileInstall{
			Type:        p.InstallType,
			Path:        p.Target,
			KeepBackups: p.KeepBackups,
		},
		StateDir: p.StateDir,
		Security: fileSecurity{PublicKeyFile: w.PublicKeyFile},
		Download: fileDownload{
			Timeout:      "20s",
			Retries:      p.Retries,
			StallTimeout: "4s",
		},
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(w.Root, "configs", p.Name+".json")
	if err := atomicWrite(path, append(data, '\n'), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// CLIError is a stable error reported by the CLI.
type CLIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// CLIResult is a completed CLI invocation.
type CLIResult struct {
	ExitCode   int              `json:"exit_code"`
	DurationMS int64            `json:"duration_ms"`
	Events     []map[string]any `json:"-"`
	Result     map[string]any   `json:"result,omitempty"`
	Error      *CLIError        `json:"error,omitempty"`
	Stdout     string           `json:"stdout,omitempty"`
	Stderr     string           `json:"stderr,omitempty"`
}

// RunCLI executes the lab CLI with --config and --json.
func (w *Workspace) RunCLI(ctx context.Context, cfg string, env []string, args ...string) CLIResult {
	cmd := w.command(ctx, cfg, env, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	started := time.Now()
	err := cmd.Run()
	code := 0
	if err != nil {
		code = exitCode(err)
	}
	return parseCLI(code, stdout.String(), stderr.String(), time.Since(started))
}

func (w *Workspace) command(ctx context.Context, cfg string, env []string, args ...string) *exec.Cmd {
	full := make([]string, 0, len(args)+4)
	if cfg != "" {
		full = append(full, "--config", cfg, "--json")
	}
	full = append(full, args...)
	cmd := exec.CommandContext(ctx, w.Binary, full...)
	cmd.Env = sanitizeLabEnv(env)
	return cmd
}

// sanitizeLabEnv removes inherited lab synchronization variables so an ambient
// WML_LAB_SYNC in the caller's shell cannot pause an unrelated child process.
func sanitizeLabEnv(extra []string) []string {
	base := os.Environ()
	out := make([]string, 0, len(base)+len(extra))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if key == "WML_LAB_SYNC" || key == "WML_LAB_SYNC_FILE" {
			continue
		}
		out = append(out, entry)
	}
	return append(out, extra...)
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	if errors.Is(err, context.Canceled) {
		return 130
	}
	return 1
}

func parseCLI(code int, stdout, stderr string, dur time.Duration) CLIResult {
	res := CLIResult{
		ExitCode:   code,
		DurationMS: dur.Milliseconds(),
		Stdout:     stdout,
		Stderr:     stderr,
	}
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			continue
		}
		typ, _ := obj["type"].(string)
		switch typ {
		case "result":
			if data, ok := obj["data"].(map[string]any); ok {
				res.Result = data
			}
		case "error":
			if e, ok := obj["error"].(map[string]any); ok {
				ce := &CLIError{}
				ce.Code, _ = e["code"].(string)
				ce.Message, _ = e["message"].(string)
				res.Error = ce
			}
		case "":
			if res.Result == nil {
				res.Result = obj
			}
		default:
			res.Events = append(res.Events, obj)
		}
	}
	if code != 0 && res.Error == nil {
		res.Error = &CLIError{Code: codeForExit(code), Message: strings.TrimSpace(stderr)}
	}
	return res
}

func codeForExit(code int) string {
	switch code {
	case 2:
		return "config"
	case 3:
		return "source"
	case 4:
		return "integrity"
	case 5:
		return "install"
	case 6:
		return "locked"
	case 130:
		return "cancelled"
	default:
		return "internal"
	}
}

// RunCLIKilledAtMarker starts a command with WML_LAB_SYNC and kills it once
// the wmlab build writes the sync marker.
func (w *Workspace) RunCLIKilledAtMarker(ctx context.Context, cfg, syncPoint, marker string, args ...string) (CLIResult, bool, error) {
	_ = os.Remove(marker)
	env := []string{"WML_LAB_SYNC=" + syncPoint, "WML_LAB_SYNC_FILE=" + marker}
	cond := func() bool {
		_, err := os.Stat(marker)
		return err == nil
	}
	return w.runUntil(ctx, cfg, env, cond, args...)
}

// RunCLIKilledWhen starts a command and kills it once ready is signalled.
func (w *Workspace) RunCLIKilledWhen(ctx context.Context, cfg string, env []string, ready <-chan struct{}, args ...string) (CLIResult, bool, error) {
	cond := func() bool {
		select {
		case <-ready:
			return true
		default:
			return false
		}
	}
	return w.runUntil(ctx, cfg, env, cond, args...)
}

func (w *Workspace) runUntil(ctx context.Context, cfg string, env []string, ready func() bool, args ...string) (CLIResult, bool, error) {
	cmd := w.command(ctx, cfg, env, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	started := time.Now()
	if err := cmd.Start(); err != nil {
		return CLIResult{}, false, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case err := <-done:
			code := 0
			if err != nil {
				code = exitCode(err)
			}
			return parseCLI(code, stdout.String(), stderr.String(), time.Since(started)), false,
				fmt.Errorf("command exited (code %d) before the interruption point", code)
		case <-deadline.C:
			_ = cmd.Process.Kill()
			<-done
			return parseCLI(-1, stdout.String(), stderr.String(), time.Since(started)), false,
				errors.New("timed out waiting for the interruption point")
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			<-done
			return parseCLI(-1, stdout.String(), stderr.String(), time.Since(started)), false, ctx.Err()
		case <-ticker.C:
			if ready() {
				_ = cmd.Process.Kill()
				<-done
				return parseCLI(-1, stdout.String(), stderr.String(), time.Since(started)), true, nil
			}
		}
	}
}

// ReadState loads persisted updater state for the workspace app.
func (w *Workspace) ReadState(stateDir string) (*state.State, error) {
	store, err := state.Open(stateDir)
	if err != nil {
		return nil, err
	}
	return store.Load(w.AppID)
}

// CheckInstalled verifies the target content against version.
func CheckInstalled(target, installType, version string) error {
	got, present, err := InstalledVersion(target, installType)
	if err != nil {
		return err
	}
	if !present {
		return fmt.Errorf("target %s is missing", target)
	}
	if got != version {
		return fmt.Errorf("target content is %s, want %s", got, version)
	}
	if installType == "file" {
		data, err := os.ReadFile(target)
		if err != nil {
			return err
		}
		want := FileVersionContent(version)
		if string(data) != want {
			return fmt.Errorf("file content %q, want %q", data, want)
		}
		return nil
	}
	app, err := os.ReadFile(filepath.Join(target, "app"))
	if err != nil {
		return err
	}
	if string(app) != "app "+version+"\n" {
		return fmt.Errorf("app content %q, want %q", app, "app "+version+"\n")
	}
	return nil
}

// InstalledVersion reads the version marker from a target.
func InstalledVersion(target, installType string) (string, bool, error) {
	if installType == "file" {
		data, err := os.ReadFile(target)
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		if err != nil {
			return "", false, err
		}
		text := strings.TrimSpace(string(data))
		if v, ok := strings.CutPrefix(text, "file "); ok {
			return v, true, nil
		}
		return text, true, nil
	}
	data, err := os.ReadFile(filepath.Join(target, "VERSION"))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return strings.TrimSpace(string(data)), true, nil
}

// LeftoverStages lists sibling staging directories for target.
func LeftoverStages(target string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Dir(target))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".wml-update-stage-") ||
			(strings.HasPrefix(name, ".wml-update-backup-") && strings.Contains(name, ".tmp")) {
			out = append(out, name)
		}
	}
	return out, nil
}

// BackupDirs lists sibling backup directories for target.
func BackupDirs(target string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Dir(target))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".wml-update-backup-") {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// SeedDirectory writes a version payload into target.
func SeedDirectory(target, version string) error {
	if err := os.MkdirAll(target, 0o755); err != nil {
		return err
	}
	for name, content := range VersionFiles(version) {
		path := filepath.Join(target, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if name == "app" {
			mode = 0o755
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			return err
		}
	}
	return nil
}

// SeedFile writes a single-file version payload into target.
func SeedFile(target, version string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	return os.WriteFile(target, []byte(FileVersionContent(version)), 0o644)
}

// FreshDir removes and recreates dir so a reused work directory starts clean.
func FreshDir(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("clean %s: %w", dir, err)
	}
	return os.MkdirAll(dir, 0o755)
}

// DirStats reports file count and total bytes under root.
func DirStats(root string) (files int, bytes int64, err error) {
	err = filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if info.Mode().IsRegular() {
			files++
			bytes += info.Size()
		}
		return nil
	})
	return files, bytes, err
}
