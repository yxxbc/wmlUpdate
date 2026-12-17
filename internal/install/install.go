// Package install applies verified artifacts transactionally. Directory and
// file installs create an on-disk journal, keep a backup and support rollback.
package install

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/yxxbc/wmlUpdate/internal/archive"
	"github.com/yxxbc/wmlUpdate/internal/bufcopy"
	"github.com/yxxbc/wmlUpdate/internal/config"
	"github.com/yxxbc/wmlUpdate/internal/diskspace"
	"github.com/yxxbc/wmlUpdate/internal/event"
	"github.com/yxxbc/wmlUpdate/internal/platform"
	"github.com/yxxbc/wmlUpdate/internal/release"
	"github.com/yxxbc/wmlUpdate/internal/state"
)

const planSchemaVersion = 1

// Plan is the serializable unit of work applied either in-process or by a
// detached helper after the application exits.
type Plan struct {
	SchemaVersion  int                `json:"schema_version"`
	ID             string             `json:"id"`
	AppID          string             `json:"app_id"`
	CurrentVersion string             `json:"current_version,omitempty"`
	Version        string             `json:"version"`
	Strategy       string             `json:"strategy"`
	Target         string             `json:"target,omitempty"`
	ArtifactPath   string             `json:"artifact_path,omitempty"`
	Stage          string             `json:"stage,omitempty"`
	Backup         string             `json:"backup,omitempty"`
	FileMode       string             `json:"file_mode,omitempty"`
	KeepBackups    int                `json:"keep_backups"`
	StateDir       string             `json:"state_dir"`
	RelaunchPath   string             `json:"relaunch_path,omitempty"`
	RelaunchArgs   []string           `json:"relaunch_args,omitempty"`
	Command        string             `json:"command,omitempty"`
	Args           []string           `json:"args,omitempty"`
	WorkDir        string             `json:"workdir,omitempty"`
	Env            map[string]string  `json:"env,omitempty"`
	CommandTimeout int                `json:"command_timeout_seconds,omitempty"`
	MacOS          config.MacOSConfig `json:"macos,omitempty"`
}

// Manager applies plans against one state store.
type Manager struct {
	Store       *state.Store
	Data        *state.State
	KeepBackups int
	Sink        event.Sink
}

func (m *Manager) warn(format string, args ...any) {
	if m.Sink != nil {
		m.Sink.Emit(event.Event{Type: event.TypeWarning, Message: fmt.Sprintf(format, args...)})
	}
}

// renameRetry waits out Windows AV/indexer sharing violations. Elsewhere it is
// an ordinary rename.
func renameRetry(ctx context.Context, from, to string) error {
	delay := 100 * time.Millisecond
	deadline := time.Now().Add(30 * time.Second)
	for {
		err := os.Rename(from, to)
		if err == nil {
			// All installation swaps are sibling renames. Flush the directory
			// before advancing the journal on a possibly different volume.
			state.SyncDir(filepath.Dir(to))
			return nil
		}
		if !retryableRenameError(err) {
			return err
		}
		if time.Now().Add(delay).After(deadline) {
			return err
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
		if delay < time.Second {
			delay *= 2
		}
	}
}

// Prepare stages an artifact for installation. It performs extraction, prefix
// stripping and preservation before any live files are touched.
func Prepare(ctx context.Context, cfg *config.Config, p platform.Platform, artifact release.Asset, artifactPath, versionString, currentVersion string, sink event.Sink) (*Plan, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg.Install.Type == "external" {
		return nil, errors.New("install.type external does not prepare a plan")
	}
	target, err := cfg.ResolveInstallPath(p)
	if cfg.Install.Type == "command" && err != nil {
		target = ""
	} else if err != nil {
		return nil, err
	}
	id, err := randomID()
	if err != nil {
		return nil, err
	}
	plan := &Plan{
		SchemaVersion:  planSchemaVersion,
		ID:             id,
		AppID:          cfg.AppID,
		CurrentVersion: currentVersion,
		Version:        versionString,
		Strategy:       cfg.Install.Type,
		Target:         target,
		ArtifactPath:   artifactPath,
		KeepBackups:    cfg.Install.KeepBackups,
		StateDir:       cfg.StateDir,
		RelaunchPath:   cfg.Install.RelaunchPath,
		RelaunchArgs:   append([]string(nil), cfg.Install.RelaunchArgs...),
		Command:        cfg.Install.Command,
		Args:           append([]string(nil), cfg.Install.Args...),
		WorkDir:        cfg.Install.WorkDir,
		Env:            cfg.Install.Env,
		CommandTimeout: int(cfg.Install.Timeout.Value().Seconds()),
		MacOS:          cfg.Install.MacOS,
	}
	if plan.Version == "" {
		return nil, errors.New("artifact version is empty")
	}

	switch plan.Strategy {
	case "directory":
		if err := plan.prepareDirectory(ctx, cfg, artifact, artifactPath, sink); err != nil {
			return nil, err
		}
	case "file":
		if err := plan.prepareFile(ctx, cfg); err != nil {
			return nil, err
		}
	case "command":
		if plan.Target != "" {
			if err := ensureSafeTarget(plan.Target, plan.StateDir); err != nil {
				return nil, err
			}
		}
	default:
		return nil, fmt.Errorf("unsupported install strategy %q", plan.Strategy)
	}
	return plan, nil
}

func (p *Plan) prepareDirectory(ctx context.Context, cfg *config.Config, artifact release.Asset, artifactPath string, sink event.Sink) error {
	if err := ensureSafeTarget(p.Target, p.StateDir); err != nil {
		return err
	}
	if info, err := os.Stat(p.Target); err == nil && !info.IsDir() {
		return fmt.Errorf("directory install target %s is not a directory", p.Target)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(p.Target)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("create install parent: %w", err)
	}
	stage, err := os.MkdirTemp(parent, ".wml-update-stage-")
	if err != nil {
		return fmt.Errorf("create staging directory: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(stage)
		}
	}()
	p.Stage = stage
	p.Backup = filepath.Join(parent, fmt.Sprintf(".wml-update-backup-%s-%s", sanitizeName(p.AppID), p.ID))
	format := artifact.Format
	if format == "" {
		format = archive.DetectFormat(artifactPath)
	}
	if format != "zip" && format != "tar.gz" && format != "tar" {
		return fmt.Errorf("directory installs require a zip, tar.gz or tar artifact, got %q", format)
	}
	if err := archive.Extract(ctx, artifactPath, stage, format, archive.ExtractOptions{
		StripComponents: cfg.Install.StripComponents,
		MaxBytes:        cfg.Download.MaxBytes,
		AllowSymlinks:   true,
	}); err != nil {
		return fmt.Errorf("extract artifact: %w", err)
	}
	if len(cfg.Install.Preserve) > 0 {
		if _, err := os.Stat(p.Target); err == nil {
			if err := preservePaths(ctx, p.Target, stage, cfg.Install.Preserve); err != nil {
				return fmt.Errorf("preserve existing files: %w", err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	mode := os.FileMode(0o755)
	if info, err := os.Stat(p.Target); err == nil {
		mode = info.Mode().Perm()
	}
	if err := os.Chmod(stage, mode); err != nil {
		return fmt.Errorf("set staging directory mode: %w", err)
	}
	cleanup = false
	if sink != nil {
		sink.Emit(event.Event{Type: event.TypeLog, Phase: "install", Message: "artifact staged"})
	}
	return nil
}

func (p *Plan) prepareFile(ctx context.Context, cfg *config.Config) error {
	if err := ensureSafeTarget(p.Target, p.StateDir); err != nil {
		return err
	}
	if info, err := os.Stat(p.Target); err == nil && info.IsDir() {
		return fmt.Errorf("file install target %s is a directory", p.Target)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(p.Target)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("create install parent: %w", err)
	}
	p.Backup = filepath.Join(parent, fmt.Sprintf(".wml-update-backup-%s-%s", sanitizeName(p.AppID), p.ID))
	stage := filepath.Join(parent, fmt.Sprintf(".wml-update-stage-%s-%s", sanitizeName(p.AppID), p.ID))
	p.Stage = stage

	mode := os.FileMode(0o755)
	if info, err := os.Stat(p.Target); err == nil {
		mode = info.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if cfg.Install.FileMode != "" {
		parsed, err := cfg.FileMode()
		if err != nil {
			return err
		}
		mode = parsed
	}
	src, err := os.Open(p.ArtifactPath)
	if err != nil {
		return fmt.Errorf("open artifact: %w", err)
	}
	defer src.Close()
	if info, err := src.Stat(); err == nil {
		if err := diskspace.Check(parent, uint64(info.Size())); err != nil {
			return err
		}
	}
	dst, err := os.OpenFile(stage, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create staged file: %w", err)
	}
	_, copyErr := bufcopy.CopyContext(ctx, dst, src)
	if copyErr == nil {
		copyErr = dst.Sync()
	}
	closeErr := dst.Close()
	if copyErr != nil {
		_ = os.Remove(stage)
		return fmt.Errorf("stage artifact: %w", copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(stage)
		return closeErr
	}
	if err := os.Chmod(stage, mode); err != nil {
		_ = os.Remove(stage)
		return err
	}
	return nil
}

func ensureSafeTarget(target, stateDir string) error {
	if target == "" {
		return errors.New("install target is empty")
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	abs = filepath.Clean(abs)
	if abs == filepath.VolumeName(abs)+string(filepath.Separator) || abs == "/" {
		return fmt.Errorf("refusing to install into filesystem root %s", abs)
	}
	home, _ := os.UserHomeDir()
	if home != "" && abs == filepath.Clean(home) {
		return errors.New("refusing to install into the user home directory")
	}
	if stateDir != "" {
		stateAbs, _ := filepath.Abs(stateDir)
		if withinPath(abs, stateAbs) {
			return fmt.Errorf("install target %s is inside the updater state directory", abs)
		}
		if withinPath(stateAbs, abs) {
			return fmt.Errorf("updater state directory is inside install target %s", abs)
		}
	}
	if info, err := os.Lstat(abs); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("install target %s is a symlink; configure the real directory", abs)
	}
	return nil
}

func withinPath(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func preservePaths(ctx context.Context, target, stage string, patterns []string) error {
	return filepath.WalkDir(target, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if p == target {
			return nil
		}
		rel, err := filepath.Rel(target, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		matched := false
		for _, pattern := range patterns {
			if ok, _ := doublestar.Match(filepath.ToSlash(pattern), relSlash); ok {
				matched = true
				break
			}
		}
		if !matched {
			return nil
		}
		if err := copyPreserved(ctx, p, filepath.Join(stage, rel), d.IsDir()); err != nil {
			return err
		}
		if d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
}

func copyPreserved(ctx context.Context, src, dst string, isDir bool) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		link, err := os.Readlink(src)
		if err != nil {
			return err
		}
		_ = os.RemoveAll(dst)
		return os.Symlink(link, dst)
	case isDir:
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
		return copyTree(ctx, src, dst)
	case info.Mode().IsRegular():
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
		return copyFile(ctx, src, dst, info.Mode().Perm())
	default:
		return fmt.Errorf("cannot preserve unsupported file type %s", src)
	}
}

func copyTree(ctx context.Context, src, dst string) error {
	dirModes := make(map[string]os.FileMode)
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
			dirModes[target] = info.Mode().Perm()
			return nil
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			_ = os.Remove(target)
			return os.Symlink(link, target)
		case info.Mode().IsRegular():
			return copyFile(ctx, p, target, info.Mode().Perm())
		default:
			return fmt.Errorf("cannot copy unsupported file type %s", p)
		}
	})
	if err != nil {
		return err
	}
	// Apply restrictive directory modes after all children exist.
	for dir, mode := range dirModes {
		if err := os.Chmod(dir, mode.Perm()&0o755); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(ctx context.Context, src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := bufcopy.CopyContext(ctx, out, in)
	if copyErr == nil {
		copyErr = out.Sync()
	}
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(dst)
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Chmod(dst, mode.Perm()&0o755)
}

// Apply performs the live installation. The caller must hold the app lock.
func (m *Manager) Apply(ctx context.Context, plan *Plan) error {
	if err := validatePlan(plan); err != nil {
		return err
	}
	if m.Data == nil {
		return errors.New("install manager has no state data")
	}
	if m.Data.Pending != nil {
		return errors.New("another install transaction is pending; run recovery first")
	}
	_, statErr := os.Lstat(plan.Target)
	targetExisted := statErr == nil
	m.Data.Pending = &state.Pending{
		ID:            plan.ID,
		Target:        plan.Target,
		Stage:         plan.Stage,
		Backup:        plan.Backup,
		Version:       plan.Version,
		Previous:      plan.CurrentVersion,
		Strategy:      plan.Strategy,
		Phase:         "prepared",
		Started:       time.Now().UTC(),
		TargetExisted: &targetExisted,
	}
	if err := m.Store.Save(m.Data); err != nil {
		m.Data.Pending = nil
		return fmt.Errorf("write install journal: %w", err)
	}
	labPoint("prepared")

	committed := false
	defer func() {
		if !committed && (plan.Strategy == "directory" || plan.Strategy == "file") {
			if err := m.restorePending(); err != nil {
				m.warn("installation recovery pending: %v", err)
			}
		}
	}()

	switch plan.Strategy {
	case "directory", "file":
		if err := m.applyReplace(ctx, plan); err != nil {
			return err
		}
	case "command":
		if err := m.applyCommand(ctx, plan); err != nil {
			m.Data.Pending.Phase = "failed"
			_ = m.Store.Save(m.Data)
			return err
		}
		m.Data.Pending.Phase = "committed"
		if err := m.Store.Save(m.Data); err != nil {
			return fmt.Errorf("record command completion: %w", err)
		}
	default:
		return fmt.Errorf("unsupported strategy %q", plan.Strategy)
	}

	committed = true
	m.complete(plan)
	return nil
}

func (m *Manager) applyReplace(ctx context.Context, plan *Plan) error {
	if _, err := os.Lstat(plan.Stage); err != nil {
		return fmt.Errorf("staged artifact is missing: %w", err)
	}
	_, targetErr := os.Lstat(plan.Target)
	targetExists := targetErr == nil
	if targetErr != nil && !errors.Is(targetErr, os.ErrNotExist) {
		return targetErr
	}
	if targetExists {
		if _, err := os.Lstat(plan.Backup); err == nil {
			return fmt.Errorf("backup path already exists: %s", plan.Backup)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect backup: %w", err)
		}
		if plan.Strategy == "directory" {
			if err := verifyMacOSSigner(ctx, plan.Target, plan.Stage, plan.MacOS); err != nil {
				return err
			}
		}
		if err := renameRetry(ctx, plan.Target, plan.Backup); err != nil {
			return fmt.Errorf("move existing installation to backup: %w (on Windows, close the application and use --defer)", err)
		}
		m.Data.Pending.Phase = "backed_up"
		if err := m.Store.Save(m.Data); err != nil {
			return fmt.Errorf("write install journal: %w", err)
		}
		labPoint("backed_up")
	}
	if err := renameRetry(ctx, plan.Stage, plan.Target); err != nil {
		return fmt.Errorf("activate staged installation: %w", err)
	}
	if plan.Strategy == "directory" {
		if err := m.applyMacOSPostInstall(ctx, plan); err != nil {
			if !targetExists {
				_ = os.RemoveAll(plan.Target)
			}
			return err
		}
	}
	labPoint("activated")
	m.Data.Pending.Phase = "committed"
	if err := m.Store.Save(m.Data); err != nil {
		// The previous on-disk phase must remain recoverable, even if the
		// state volume filled up after activation.
		if targetExists {
			m.Data.Pending.Phase = "backed_up"
		} else {
			_ = os.RemoveAll(plan.Target)
		}
		return fmt.Errorf("record committed installation: %w", err)
	}
	labPoint("committed")
	return nil
}

func (m *Manager) applyCommand(ctx context.Context, plan *Plan) error {
	command := expandPlaceholders(plan.Command, plan)
	if command == "" {
		return errors.New("install command is empty")
	}
	args := make([]string, len(plan.Args))
	for i, a := range plan.Args {
		args[i] = expandPlaceholders(a, plan)
	}
	timeout := time.Duration(plan.CommandTimeout) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, command, args...)
	cmd.Dir = plan.WorkDir
	cmd.Env = os.Environ()
	for k, v := range plan.Env {
		cmd.Env = append(cmd.Env, k+"="+expandPlaceholders(v, plan))
	}
	out := &limitedBuffer{limit: 1 << 20}
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Run(); err != nil {
		if runCtx.Err() != nil {
			return fmt.Errorf("installer timed out after %s: %w", timeout, runCtx.Err())
		}
		msg := strings.TrimSpace(out.String())
		if msg != "" {
			return fmt.Errorf("installer failed: %w: %s", err, msg)
		}
		return fmt.Errorf("installer failed: %w", err)
	}
	if m.Sink != nil {
		if msg := strings.TrimSpace(out.String()); msg != "" {
			m.Sink.Emit(event.Event{Type: event.TypeLog, Phase: "install", Message: msg})
		}
	}
	return nil
}

func (m *Manager) complete(plan *Plan) {
	prev := plan.CurrentVersion
	m.Data.InstalledVersion = plan.Version
	m.Data.LastUpdate = &state.Record{
		Version:         plan.Version,
		PreviousVersion: prev,
		InstalledAt:     time.Now().UTC(),
		Strategy:        plan.Strategy,
	}
	if plan.Backup != "" {
		if _, err := os.Stat(plan.Backup); err == nil {
			m.Data.Backups = append(m.Data.Backups, state.Backup{
				ID:        plan.ID,
				Path:      plan.Backup,
				Target:    plan.Target,
				Version:   prev,
				Strategy:  plan.Strategy,
				CreatedAt: time.Now().UTC(),
			})
		}
	}
	// Drop the journal before pruning, so a failed cleanup cannot leave the
	// state pointing at an inconsistent transaction.
	m.Data.Pending = nil
	if err := m.Store.Save(m.Data); err != nil {
		m.warn("installation applied but state could not be saved: %v", err)
		return
	}
	labPoint("completed")
	m.trimBackups(plan.KeepBackups)
	if err := m.Store.Save(m.Data); err != nil {
		m.warn("state backup pruning could not be saved: %v", err)
	}
	_ = os.RemoveAll(plan.Stage)
	_ = os.Remove(PlanPath(plan.StateDir, plan.ID))
	m.launch(plan)
}

// PlanPath returns the conventional helper plan path for a transaction.
func PlanPath(stateDir, id string) string {
	return filepath.Join(stateDir, "plans", id+".json")
}

func (m *Manager) trimBackups(keep int) {
	if keep < 0 {
		keep = 0
	}
	if len(m.Data.Backups) <= keep {
		return
	}
	remove := m.Data.Backups[:len(m.Data.Backups)-keep]
	m.Data.Backups = append([]state.Backup(nil), m.Data.Backups[len(m.Data.Backups)-keep:]...)
	for _, b := range remove {
		if b.Path != "" {
			_ = os.RemoveAll(b.Path)
		}
	}
}

func (m *Manager) restorePending() error {
	p := m.Data.Pending
	if p == nil {
		return nil
	}
	if p.Phase == "backed_up" {
		target, backup, stage, err := inspectSwap(p, m.Store.Dir)
		if err != nil {
			return err
		}
		if !backup || (target && stage) {
			return errors.New("cannot safely restore interrupted swap")
		}
		// Keep the failed tree intact until the backup has been restored.
		if target {
			if err := renameRetry(context.Background(), p.Target, p.Stage); err != nil {
				return fmt.Errorf("move failed installation aside: %w", err)
			}
		}
		if err := renameRetry(context.Background(), p.Backup, p.Target); err != nil {
			return fmt.Errorf("restore backup: %w", err)
		}
		labPoint("restore_restored")
	}
	if p.Stage != "" {
		if err := os.RemoveAll(p.Stage); err != nil {
			return err
		}
	}
	m.Data.Pending = nil
	if err := m.Store.Save(m.Data); err != nil {
		m.Data.Pending = p
		return err
	}
	return nil
}

func (m *Manager) launch(plan *Plan) {
	if plan.RelaunchPath == "" {
		return
	}
	path := expandPlaceholders(plan.RelaunchPath, plan)
	args := make([]string, len(plan.RelaunchArgs))
	for i, a := range plan.RelaunchArgs {
		args[i] = expandPlaceholders(a, plan)
	}
	delays := []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second}
	for attempt := 0; attempt <= len(delays); attempt++ {
		cmd := exec.Command(path, args...)
		if plan.Target != "" {
			cmd.Dir = plan.Target
		}
		cmd.Stdout, cmd.Stderr, cmd.Stdin = nil, nil, nil
		detach(cmd)
		if err := cmd.Start(); err == nil {
			_ = cmd.Process.Release()
			return
		} else if attempt == len(delays) {
			m.warn("update installed but relaunch failed after retries: %v", err)
			return
		}
		time.Sleep(delays[attempt])
	}
}

func expandPlaceholders(s string, plan *Plan) string {
	r := strings.NewReplacer(
		"{artifact}", plan.ArtifactPath,
		"{install_dir}", plan.Target,
		"{target}", plan.Target,
		"{version}", plan.Version,
		"{previous_version}", plan.CurrentVersion,
		"{state_dir}", plan.StateDir,
	)
	return r.Replace(s)
}

func validatePlan(plan *Plan) error {
	if plan == nil {
		return errors.New("nil install plan")
	}
	if plan.SchemaVersion != planSchemaVersion {
		return fmt.Errorf("unsupported plan schema %d", plan.SchemaVersion)
	}
	switch plan.Strategy {
	case "directory", "file":
		if plan.Target == "" || plan.Stage == "" {
			return errors.New("plan is missing target or stage")
		}
		if !filepath.IsAbs(plan.Target) || !filepath.IsAbs(plan.Stage) {
			return errors.New("plan target and stage must be absolute")
		}
		if filepath.Dir(plan.Stage) != filepath.Dir(plan.Target) {
			return errors.New("stage and target must be on the same filesystem and parent")
		}
		if plan.Backup != "" && filepath.Dir(plan.Backup) != filepath.Dir(plan.Target) {
			return errors.New("backup must be a sibling of the target")
		}
		if err := ensureSafeTarget(plan.Target, plan.StateDir); err != nil {
			return err
		}
	case "command":
		if plan.Command == "" {
			return errors.New("plan is missing install command")
		}
	default:
		return fmt.Errorf("unsupported plan strategy %q", plan.Strategy)
	}
	return nil
}

var (
	macCodeTeam = codeTeam
	macVerify   = verifyCodeSignature
)

// verifyMacOSSigner enforces signer continuity when replacing a signed .app.
// Ad-hoc signing deliberately replaces the signer and is exempt.
func verifyMacOSSigner(ctx context.Context, installed, staged string, cfg config.MacOSConfig) error {
	if runtime.GOOS != "darwin" || cfg.AllowSignerChange || cfg.AdHocSign {
		return nil
	}
	if !strings.HasSuffix(strings.ToLower(installed), ".app") {
		return nil
	}
	want := macCodeTeam(ctx, installed)
	if want == "" {
		return nil // unsigned or ad-hoc installed app
	}
	if err := macVerify(ctx, staged); err != nil {
		return fmt.Errorf("downloaded app signature is invalid: %w", err)
	}
	got := macCodeTeam(ctx, staged)
	if got != want {
		return fmt.Errorf("downloaded app is signed by team %q, installed app by %q; set install.macos.allow_signer_change to override", got, want)
	}
	return nil
}

func verifyCodeSignature(ctx context.Context, app string) error {
	tctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(tctx, "/usr/bin/codesign", "--verify", "--deep", "--strict", app).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func codeTeam(ctx context.Context, app string) string {
	tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(tctx, "/usr/bin/codesign", "-dv", "--verbose=2", app).CombinedOutput()
	for _, line := range strings.Split(string(out), "\n") {
		if value, ok := strings.CutPrefix(line, "TeamIdentifier="); ok && value != "not set" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func (m *Manager) applyMacOSPostInstall(ctx context.Context, plan *Plan) error {
	if runtime.GOOS != "darwin" || (!plan.MacOS.RemoveQuarantine && !plan.MacOS.AdHocSign) {
		return nil
	}
	if plan.MacOS.RemoveQuarantine {
		out := &limitedBuffer{limit: 64 << 10}
		cmd := exec.CommandContext(ctx, "/usr/bin/xattr", "-dr", "com.apple.quarantine", plan.Target)
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Run(); err != nil {
			m.warn("could not remove quarantine from %s: %v (%s)", plan.Target, err, strings.TrimSpace(out.String()))
		}
	}
	if plan.MacOS.AdHocSign {
		if !strings.HasSuffix(strings.ToLower(plan.Target), ".app") {
			m.warn("ad_hoc_sign is enabled but target %s is not an .app bundle; skipping codesign", plan.Target)
			return nil
		}
		tctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		out := &limitedBuffer{limit: 256 << 10}
		cmd := exec.CommandContext(tctx, "/usr/bin/codesign", "--force", "--deep", "--sign", "-", plan.Target)
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Run(); err != nil {
			if tctx.Err() != nil {
				return fmt.Errorf("ad-hoc codesign timed out: %w", tctx.Err())
			}
			return fmt.Errorf("ad-hoc codesign failed: %w: %s", err, strings.TrimSpace(out.String()))
		}
	}
	return nil
}

// Rollback restores the most recent retained backup.
func (m *Manager) Rollback(ctx context.Context) (*state.Backup, error) {
	if m.Data.Pending != nil {
		return nil, errors.New("cannot roll back while an install transaction is pending")
	}
	if len(m.Data.Backups) == 0 {
		return nil, errors.New("no backup is available to roll back")
	}
	b := m.Data.Backups[len(m.Data.Backups)-1]
	if b.Strategy != "directory" && b.Strategy != "file" {
		return nil, fmt.Errorf("strategy %q cannot be rolled back", b.Strategy)
	}
	if _, err := os.Lstat(b.Path); err != nil {
		return nil, fmt.Errorf("backup is missing: %w", err)
	}
	if err := ensureSafeTarget(b.Target, m.Store.Dir); err != nil {
		return nil, err
	}
	failed := b.Path + ".failed-" + b.ID
	_, targetErr := os.Lstat(b.Target)
	targetExists := targetErr == nil
	if targetErr != nil && !errors.Is(targetErr, os.ErrNotExist) {
		return nil, targetErr
	}
	if targetExists {
		if err := renameRetry(ctx, b.Target, failed); err != nil {
			return nil, fmt.Errorf("move current installation aside: %w", err)
		}
	}
	if err := renameRetry(ctx, b.Path, b.Target); err != nil {
		if targetExists {
			_ = renameRetry(ctx, failed, b.Target)
		}
		return nil, fmt.Errorf("restore backup: %w", err)
	}
	m.Data.InstalledVersion = b.Version
	m.Data.LastUpdate = &state.Record{
		Version:     b.Version,
		InstalledAt: time.Now().UTC(),
		Strategy:    "rollback",
	}
	m.Data.Backups = m.Data.Backups[:len(m.Data.Backups)-1]
	if err := m.Store.Save(m.Data); err != nil {
		return nil, fmt.Errorf("save rollback state: %w", err)
	}
	if targetExists {
		_ = os.RemoveAll(failed)
	}
	_ = ctx
	return &b, nil
}

// Recover repairs or completes an interrupted installation. It must be called
// while holding the app lock and returns human-readable warnings.
func (m *Manager) Recover() ([]string, error) {
	p := m.Data.Pending
	if p == nil {
		return nil, nil
	}
	next := *m.Data
	var warnings []string
	switch p.Strategy {
	case "directory", "file":
		if p.Phase != "prepared" && p.Phase != "backed_up" && p.Phase != "committed" {
			return nil, fmt.Errorf("recover: unknown phase %q", p.Phase)
		}
		targetExists, backupExists, stageExists, err := inspectSwap(p, m.Store.Dir)
		if err != nil {
			return nil, err
		}
		switch {
		// Restoring the old target consumes the backup. If recovery itself
		// crashed after stage cleanup, only a completed swap still has both.
		// A first install has no backup: an activated target without a stage
		// is the committed new tree even if the journal write was interrupted.
		case targetExists && !stageExists && (p.Phase == "committed" || (p.Phase == "backed_up" && backupExists) ||
			(p.Phase == "prepared" && !backupExists && p.TargetExisted != nil && !*p.TargetExisted)):
			next.InstalledVersion = p.Version
			next.LastUpdate = &state.Record{
				Version:         p.Version,
				PreviousVersion: p.Previous,
				InstalledAt:     time.Now().UTC(),
				Strategy:        p.Strategy,
			}
			if backupExists {
				next.Backups = append(next.Backups, state.Backup{
					ID: p.ID, Path: p.Backup, Target: p.Target, Version: p.Previous, Strategy: p.Strategy, CreatedAt: time.Now().UTC(),
				})
			}
			warnings = append(warnings, "completed an interrupted installation")
		case backupExists && !targetExists:
			if p.Phase == "committed" {
				// If interrupted again after restoring the old target, do not
				// mistake it for the committed new version.
				p.Phase = "backed_up"
				if err := m.Store.Save(m.Data); err != nil {
					p.Phase = "committed"
					return nil, fmt.Errorf("recover: record restore intent: %w", err)
				}
			}
			if err := renameRetry(context.Background(), p.Backup, p.Target); err != nil {
				return nil, fmt.Errorf("recover: restore backup: %w", err)
			}
			labPoint("recover_restored")
			warnings = append(warnings, "restored the previous version after an interrupted installation")
		case backupExists || p.Phase == "committed" || (p.Phase == "backed_up" && !targetExists):
			return nil, errors.New("recover: inconsistent installation paths; retaining journal for manual recovery")
		default:
			warnings = append(warnings, "cleared an incomplete installation with no backup")
		}
		if stageExists {
			if err := os.RemoveAll(p.Stage); err != nil {
				return nil, fmt.Errorf("recover: remove stage: %w", err)
			}
		}
		labPoint("recover_stage_removed")
	case "command":
		warnings = append(warnings, "cleared an interrupted command installer journal; verify the application manually")
	default:
		return nil, fmt.Errorf("recover: unknown strategy %q", p.Strategy)
	}
	next.Pending = nil
	if err := m.Store.Save(&next); err != nil {
		return warnings, err
	}
	*m.Data = next
	return warnings, nil
}

// Never interpret access errors, aliases or unexpected file types as
// missing transaction paths: cleanup could otherwise destroy a usable copy.
func inspectSwap(p *state.Pending, stateDir string) (target, backup, stage bool, err error) {
	var seen []os.FileInfo
	for i, path := range []string{p.Target, p.Backup, p.Stage} {
		if path == "" && i != 0 {
			continue
		}
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Dir(path) != filepath.Dir(p.Target) {
			return false, false, false, fmt.Errorf("recover: invalid transaction path %q", path)
		}
		if err := ensureSafeTarget(path, stateDir); err != nil {
			return false, false, false, fmt.Errorf("recover: %w", err)
		}
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, false, false, fmt.Errorf("recover: inspect path: %w", err)
		}
		if (p.Strategy == "file" && !info.Mode().IsRegular()) || (p.Strategy == "directory" && !info.IsDir()) {
			return false, false, false, fmt.Errorf("recover: unexpected type at %s", path)
		}
		for _, prev := range seen {
			if os.SameFile(prev, info) {
				return false, false, false, errors.New("recover: transaction paths alias each other")
			}
		}
		seen = append(seen, info)
		switch i {
		case 0:
			target = true
		case 1:
			backup = true
		case 2:
			stage = true
		}
	}
	return target, backup, stage, nil
}

// WritePlan atomically writes a plan for the detached helper.
func WritePlan(path string, plan *Plan) error {
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".plan-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// ReadPlan reads a helper plan.
func ReadPlan(path string) (*Plan, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var plan Plan
	if err := json.Unmarshal(data, &plan); err != nil {
		return nil, err
	}
	if err := validatePlan(&plan); err != nil {
		return nil, err
	}
	return &plan, nil
}

func randomID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func sanitizeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := b.String()
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}

type limitedBuffer struct {
	limit int
	data  []byte
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	remaining := b.limit - len(b.data)
	if remaining > 0 {
		if len(p) < remaining {
			remaining = len(p)
		}
		b.data = append(b.data, p[:remaining]...)
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string { return string(b.data) }
