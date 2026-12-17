package lab

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func suiteInterrupt(ctx context.Context, r *runner) {
	points := []string{"prepared", "backed_up", "activated", "committed", "completed"}
	for _, strategy := range []string{"directory", "file"} {
		for _, start := range []string{"fresh", "upgrade"} {
			for _, point := range points {
				if start == "fresh" && point == "backed_up" {
					continue
				}
				if r.opts.Quick && !quickInterruptCase(strategy, start, point) {
					continue
				}
				strategy, start, point := strategy, start, point
				name := fmt.Sprintf("%s/%s/%s", strategy, start, point)
				r.caseRun(ctx, "interrupt", name, func(c context.Context) (outcome, error) {
					return runInterruptCase(c, r.ws, strategy, start, point)
				})
			}
		}
	}
	r.caseRun(ctx, "interrupt", "directory/upgrade/recover-restored-interrupted", func(c context.Context) (outcome, error) {
		return runRecoveryInterrupt(c, r.ws, "backed_up", "recover_restored", "1.0.0")
	})
	r.caseRun(ctx, "interrupt", "directory/upgrade/recover-commit-interrupted", func(c context.Context) (outcome, error) {
		return runRecoveryInterrupt(c, r.ws, "committed", "recover_stage_removed", "2.0.0")
	})
	if !r.opts.Quick {
		r.caseRun(ctx, "interrupt", "file/upgrade/recover-restored-interrupted", func(c context.Context) (outcome, error) {
			return runRecoveryInterruptStrategy(c, r.ws, "file", "backed_up", "recover_restored", "1.0.0")
		})
	}
	r.caseRun(ctx, "interrupt", "release-build-ignores-lab-sync", func(c context.Context) (outcome, error) {
		return runReleaseBuildControl(c, r.ws)
	})
}

func quickInterruptCase(strategy, start, point string) bool {
	if strategy == "directory" {
		return true
	}
	if start == "fresh" && point == "activated" {
		return true
	}
	if start == "upgrade" && (point == "backed_up" || point == "committed") {
		return true
	}
	return false
}

type interruptSetup struct {
	strategy string
	start    string
	dir      string
	target   string
	stateDir string
	cfg      string
	prev     string
	next     string
}

func prepareInterruptSetup(ctx context.Context, ws *Workspace, strategy, start, tag string) (*interruptSetup, error) {
	s := &interruptSetup{
		strategy: strategy,
		start:    start,
		dir:      filepath.Join(ws.Root, "interrupt", tag),
		prev:     "1.0.0",
		next:     "2.0.0",
	}
	if err := FreshDir(s.dir); err != nil {
		return nil, err
	}
	s.stateDir = filepath.Join(s.dir, "state")
	if strategy == "file" {
		s.target = filepath.Join(s.dir, "app", "binary.bin")
	} else {
		s.target = filepath.Join(s.dir, "app", "current")
	}
	cfg, err := ws.WriteConfig(ConfigParams{
		Name:           "interrupt-" + tag,
		InstallType:    strategy,
		Target:         s.target,
		StateDir:       s.stateDir,
		CurrentVersion: s.prev,
	})
	if err != nil {
		return nil, err
	}
	s.cfg = cfg
	if start == "upgrade" {
		if strategy == "file" {
			if err := SeedFile(s.target, s.prev); err != nil {
				return nil, err
			}
		} else {
			if err := SeedDirectory(s.target, s.prev); err != nil {
				return nil, err
			}
		}
		res := ws.RunCLI(ctx, cfg, nil, "mark", "--version", s.prev)
		if res.ExitCode != 0 {
			return nil, fmt.Errorf("seed installed state: %s", cliFailure(res))
		}
	}
	if strategy == "file" {
		if err := ws.PublishFile(s.next, FileVersionContent(s.next)); err != nil {
			return nil, err
		}
	} else {
		if err := ws.PublishDirectory(s.next, VersionFiles(s.next)); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func runInterruptCase(ctx context.Context, ws *Workspace, strategy, start, point string) (outcome, error) {
	tag := strings.Join([]string{strategy, start, point}, "-")
	s, err := prepareInterruptSetup(ctx, ws, strategy, start, tag)
	if err != nil {
		return outcome{}, err
	}
	marker := filepath.Join(s.dir, "sync.marker")
	_ = os.Remove(marker)
	res, killed, err := ws.RunCLIKilledAtMarker(ctx, s.cfg, point, marker, "update", "--current-version", s.prev)
	if err != nil {
		return outcome{}, err
	}
	if !killed {
		return outcome{}, fmt.Errorf("sync point %q was not reached (exit %d, error %v)", point, res.ExitCode, res.Error)
	}
	rec := ws.RunCLI(ctx, s.cfg, nil, "update", "--current-version", "9.9.9")
	if rec.ExitCode != 0 {
		return outcome{}, fmt.Errorf("recovery failed: %s", cliFailure(rec))
	}
	st, err := ws.ReadState(s.stateDir)
	if err != nil {
		return outcome{}, fmt.Errorf("read state after recovery: %w", err)
	}
	if st.Pending != nil {
		return outcome{}, fmt.Errorf("pending transaction remains after recovery: %+v", st.Pending)
	}

	wantVersion := s.prev
	wantPresent := true
	wantBackups := 0
	switch {
	case start == "fresh" && point == "prepared":
		wantVersion, wantPresent = "", false
	case start == "fresh":
		wantVersion = s.next
	case start == "upgrade" && (point == "prepared" || point == "backed_up"):
		wantVersion = s.prev
	case start == "upgrade":
		wantVersion = s.next
		wantBackups = 1
	}
	gotVersion, present, err := InstalledVersion(s.target, strategy)
	if err != nil {
		return outcome{}, err
	}
	if present != wantPresent {
		return outcome{}, fmt.Errorf("target present=%v, want %v", present, wantPresent)
	}
	if wantPresent {
		if err := CheckInstalled(s.target, strategy, wantVersion); err != nil {
			return outcome{}, err
		}
	}
	if st.InstalledVersion != wantVersion {
		return outcome{}, fmt.Errorf("state installed_version=%q, want %q (target=%q)", st.InstalledVersion, wantVersion, gotVersion)
	}
	if len(st.Backups) != wantBackups {
		return outcome{}, fmt.Errorf("state backups=%d, want %d", len(st.Backups), wantBackups)
	}
	backupDirs, err := BackupDirs(s.target)
	if err != nil {
		return outcome{}, err
	}
	if len(backupDirs) != wantBackups {
		return outcome{}, fmt.Errorf("on-disk backup dirs=%d, want %d (%v)", len(backupDirs), wantBackups, backupDirs)
	}
	for _, b := range st.Backups {
		if _, err := os.Stat(b.Path); err != nil {
			return outcome{}, fmt.Errorf("recorded backup missing: %v", err)
		}
	}
	stages, err := LeftoverStages(s.target)
	if err != nil {
		return outcome{}, err
	}
	if len(stages) != 0 {
		return outcome{}, fmt.Errorf("staging directories remain: %v", stages)
	}

	before := *st
	again := ws.RunCLI(ctx, s.cfg, nil, "update", "--current-version", "9.9.9")
	if again.ExitCode != 0 {
		return outcome{}, fmt.Errorf("second recovery failed: %s", cliFailure(again))
	}
	st2, err := ws.ReadState(s.stateDir)
	if err != nil {
		return outcome{}, err
	}
	if st2.Pending != nil || st2.InstalledVersion != before.InstalledVersion || len(st2.Backups) != len(before.Backups) {
		return outcome{}, fmt.Errorf("second recovery changed state: %+v -> %+v", before, st2)
	}
	if wantPresent {
		if err := CheckInstalled(s.target, strategy, wantVersion); err != nil {
			return outcome{}, fmt.Errorf("second recovery content: %w", err)
		}
	}

	return outcome{
		details: map[string]any{
			"strategy":         strategy,
			"start":            start,
			"point":            point,
			"installed_before": s.prev,
			"release":          s.next,
			"recovered":        wantVersion,
			"target_present":   wantPresent,
			"backups":          len(st.Backups),
			"killed_exit":      res.ExitCode,
		},
		notes: []string{"SIGKILL/terminate at sync point; no graceful shutdown path ran"},
	}, nil
}

func runRecoveryInterrupt(ctx context.Context, ws *Workspace, firstPoint, recoverPoint, wantFinal string) (outcome, error) {
	return runRecoveryInterruptStrategy(ctx, ws, "directory", firstPoint, recoverPoint, wantFinal)
}

func runRecoveryInterruptStrategy(ctx context.Context, ws *Workspace, strategy, firstPoint, recoverPoint, wantFinal string) (outcome, error) {
	tag := strings.Join([]string{"recovery", strategy, firstPoint, recoverPoint}, "-")
	s, err := prepareInterruptSetup(ctx, ws, strategy, "upgrade", tag)
	if err != nil {
		return outcome{}, err
	}
	marker1 := filepath.Join(s.dir, "sync-1.marker")
	if _, killed, err := ws.RunCLIKilledAtMarker(ctx, s.cfg, firstPoint, marker1, "update", "--current-version", s.prev); err != nil || !killed {
		if err != nil {
			return outcome{}, fmt.Errorf("first interruption: %w", err)
		}
		return outcome{}, errors.New("first interruption point not reached")
	}
	marker2 := filepath.Join(s.dir, "sync-2.marker")
	if _, killed, err := ws.RunCLIKilledAtMarker(ctx, s.cfg, recoverPoint, marker2, "update", "--current-version", "9.9.9"); err != nil || !killed {
		if err != nil {
			return outcome{}, fmt.Errorf("recovery interruption: %w", err)
		}
		return outcome{}, errors.New("recovery interruption point not reached")
	}
	final := ws.RunCLI(ctx, s.cfg, nil, "update", "--current-version", "9.9.9")
	if final.ExitCode != 0 {
		return outcome{}, fmt.Errorf("final recovery failed: %s", cliFailure(final))
	}
	if err := CheckInstalled(s.target, strategy, wantFinal); err != nil {
		return outcome{}, err
	}
	st, err := ws.ReadState(s.stateDir)
	if err != nil {
		return outcome{}, err
	}
	if st.Pending != nil {
		return outcome{}, fmt.Errorf("pending remains after final recovery: %+v", st.Pending)
	}
	if st.InstalledVersion != wantFinal {
		return outcome{}, fmt.Errorf("installed_version=%q, want %q", st.InstalledVersion, wantFinal)
	}
	if wantFinal == s.prev && len(st.Backups) != 0 {
		return outcome{}, fmt.Errorf("restored old version but kept %d backup(s)", len(st.Backups))
	}
	if wantFinal == s.next && len(st.Backups) != 1 {
		return outcome{}, fmt.Errorf("committed new version with %d backups, want 1", len(st.Backups))
	}
	stages, err := LeftoverStages(s.target)
	if err != nil {
		return outcome{}, err
	}
	if len(stages) != 0 {
		return outcome{}, fmt.Errorf("staging directories remain: %v", stages)
	}
	return outcome{details: map[string]any{
		"strategy":      strategy,
		"first_point":   firstPoint,
		"recover_point": recoverPoint,
		"final_version": wantFinal,
		"backups":       len(st.Backups),
	}}, nil
}

func runReleaseBuildControl(ctx context.Context, ws *Workspace) (outcome, error) {
	normal, err := ws.NormalBinary(ctx)
	if err != nil {
		return outcome{}, err
	}
	dir := filepath.Join(ws.Root, "interrupt", "release-control")
	target := filepath.Join(dir, "app", "current")
	stateDir := filepath.Join(dir, "state")
	cfg, err := ws.WriteConfig(ConfigParams{
		Name:           "interrupt-release-control",
		InstallType:    "directory",
		Target:         target,
		StateDir:       stateDir,
		CurrentVersion: "1.0.0",
	})
	if err != nil {
		return outcome{}, err
	}
	if err := ws.PublishDirectory("2.0.0", VersionFiles("2.0.0")); err != nil {
		return outcome{}, err
	}
	marker := filepath.Join(dir, "should-not-exist.marker")
	_ = os.Remove(marker)
	cmd := exec.CommandContext(ctx, normal, "--config", cfg, "--json", "update", "--current-version", "1.0.0")
	cmd.Env = append(os.Environ(), "WML_LAB_SYNC=prepared", "WML_LAB_SYNC_FILE="+marker)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	started := time.Now()
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		return outcome{}, err
	}
	go func() { done <- cmd.Wait() }()
	var runErr error
	select {
	case runErr = <-done:
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		return outcome{}, errors.New("release binary timed out")
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		<-done
		return outcome{}, ctx.Err()
	}
	code := 0
	if runErr != nil {
		code = exitCode(runErr)
	}
	res := parseCLI(code, stdout.String(), stderr.String(), time.Since(started))
	if res.ExitCode != 0 {
		return outcome{}, fmt.Errorf("release build failed: %s", cliFailure(res))
	}
	if _, err := os.Stat(marker); err == nil {
		return outcome{}, errors.New("release binary honored WML_LAB_SYNC")
	}
	if err := CheckInstalled(target, "directory", "2.0.0"); err != nil {
		return outcome{}, err
	}
	return outcome{details: map[string]any{
		"sync_marker_created": false,
		"installed":           "2.0.0",
	}}, nil
}

func cliFailure(res CLIResult) string {
	if res.Error != nil {
		return fmt.Sprintf("code=%s message=%s exit=%d stderr=%s", res.Error.Code, res.Error.Message, res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return fmt.Sprintf("exit=%d stderr=%s", res.ExitCode, strings.TrimSpace(res.Stderr))
}
