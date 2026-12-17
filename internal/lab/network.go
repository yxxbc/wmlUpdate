package lab

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	wmlupdate "github.com/yxxbc/wmlUpdate"
	"github.com/yxxbc/wmlUpdate/internal/manifest"
)

func suiteNetwork(ctx context.Context, r *runner) {
	r.caseRun(ctx, "network", "metadata-503-retries", func(c context.Context) (outcome, error) {
		return runMetadataRetry(c, r.ws, 503, 2)
	})
	r.caseRun(ctx, "network", "metadata-429-retry-after", func(c context.Context) (outcome, error) {
		return runMetadataRetry(c, r.ws, 429, 1)
	})
	r.caseRun(ctx, "network", "download-truncated-resumes", func(c context.Context) (outcome, error) {
		return runTruncatedDownload(c, r.ws)
	})
	r.caseRun(ctx, "network", "download-interrupted-then-rerun", func(c context.Context) (outcome, error) {
		return runInterruptedDownload(c, r.ws)
	})
	r.caseRun(ctx, "network", "checksum-mismatch-rejected", func(c context.Context) (outcome, error) {
		return runChecksumMismatch(c, r.ws)
	})
	r.caseRun(ctx, "network", "tampered-manifest-signature-rejected", func(c context.Context) (outcome, error) {
		return runTamperedManifest(c, r.ws)
	})
	r.caseRun(ctx, "network", "unreachable-source-keeps-target", func(c context.Context) (outcome, error) {
		return runUnreachableSource(c, r.ws)
	})
	r.caseRun(ctx, "network", "sdk-snapshot-ignores-later-manifest", func(c context.Context) (outcome, error) {
		return runSnapshotManifestSwap(c, r.ws)
	})
	r.caseRun(ctx, "network", "sdk-checksum-rejects-swapped-artifact", func(c context.Context) (outcome, error) {
		return runSwappedArtifact(c, r.ws)
	})
}

type networkSetup struct {
	dir      string
	target   string
	stateDir string
	cfg      string
}

func setupNetwork(ctx context.Context, ws *Workspace, tag string, keepBackups int, retries int) (*networkSetup, error) {
	dir := filepath.Join(ws.Root, "network", tag)
	if err := FreshDir(dir); err != nil {
		return nil, err
	}
	s := &networkSetup{
		dir:      dir,
		target:   filepath.Join(dir, "app", "current"),
		stateDir: filepath.Join(dir, "state"),
	}
	cfg, err := ws.WriteConfig(ConfigParams{
		Name:           "network-" + tag,
		InstallType:    "directory",
		Target:         s.target,
		StateDir:       s.stateDir,
		CurrentVersion: "1.0.0",
		KeepBackups:    keepBackups,
		Retries:        retries,
	})
	if err != nil {
		return nil, err
	}
	s.cfg = cfg
	return s, nil
}

func seedUpgradeMarked(ctx context.Context, ws *Workspace, s *networkSetup) error {
	if err := SeedDirectory(s.target, "1.0.0"); err != nil {
		return err
	}
	res := ws.RunCLI(ctx, s.cfg, nil, "mark", "--version", "1.0.0")
	if res.ExitCode != 0 {
		return fmt.Errorf("mark installed: %s", cliFailure(res))
	}
	return nil
}

func runMetadataRetry(ctx context.Context, ws *Workspace, status, failures int) (outcome, error) {
	tag := fmt.Sprintf("metadata-%d", status)
	s, err := setupNetwork(ctx, ws, tag, 1, 2)
	if err != nil {
		return outcome{}, err
	}
	if err := ws.PublishDirectory("2.0.0", VersionFiles("2.0.0")); err != nil {
		return outcome{}, err
	}
	before := ws.Server.Count("/manifest.json")
	ws.Server.FailNext("/manifest.json", failures, status)
	res := ws.RunCLI(ctx, s.cfg, nil, "update", "--current-version", "1.0.0")
	if res.ExitCode != 0 {
		return outcome{}, fmt.Errorf("update failed after transient %d: %s", status, cliFailure(res))
	}
	if err := CheckInstalled(s.target, "directory", "2.0.0"); err != nil {
		return outcome{}, err
	}
	attempts := ws.Server.Count("/manifest.json") - before
	if attempts < failures+1 {
		return outcome{}, fmt.Errorf("manifest attempts=%d, want at least %d", attempts, failures+1)
	}
	return outcome{details: map[string]any{
		"status":            status,
		"injected_failures": failures,
		"manifest_requests": attempts,
		"installed":         "2.0.0",
	}}, nil
}

func runTruncatedDownload(ctx context.Context, ws *Workspace) (outcome, error) {
	s, err := setupNetwork(ctx, ws, "truncated", 1, 2)
	if err != nil {
		return outcome{}, err
	}
	if err := ws.PublishDirectory("2.0.0", VersionFiles("2.0.0")); err != nil {
		return outcome{}, err
	}
	artifactPath := "/app-2.0.0.zip"
	before := ws.Server.Count(artifactPath)
	rangesBefore := ws.Server.RangeRequests()
	ws.Server.TruncateNext(artifactPath, 1, 32)
	res := ws.RunCLI(ctx, s.cfg, nil, "update", "--current-version", "1.0.0")
	if res.ExitCode != 0 {
		return outcome{}, fmt.Errorf("update after truncated response failed: %s", cliFailure(res))
	}
	if err := CheckInstalled(s.target, "directory", "2.0.0"); err != nil {
		return outcome{}, err
	}
	requests := ws.Server.Count(artifactPath) - before
	ranges := ws.Server.RangeRequests() - rangesBefore
	if requests < 2 {
		return outcome{}, fmt.Errorf("artifact requests=%d, expected a retry/resume", requests)
	}
	if ranges < 1 {
		return outcome{}, fmt.Errorf("range requests=%d, expected resume after partial bytes", ranges)
	}
	parts, _ := filepath.Glob(filepath.Join(s.stateDir, "downloads", "*.part"))
	if len(parts) != 0 {
		return outcome{}, fmt.Errorf("partial download left behind: %v", parts)
	}
	return outcome{details: map[string]any{
		"artifact_requests": requests,
		"range_requests":    ranges,
		"installed":         "2.0.0",
	}}, nil
}

func runInterruptedDownload(ctx context.Context, ws *Workspace) (outcome, error) {
	s, err := setupNetwork(ctx, ws, "interrupted-download", 1, 2)
	if err != nil {
		return outcome{}, err
	}
	if err := ws.PublishDirectory("2.0.0", VersionFiles("2.0.0")); err != nil {
		return outcome{}, err
	}
	artifactPath := "/app-2.0.0.zip"
	reached, release := ws.Server.HoldNext(artifactPath, 32)
	defer release()
	// Give the child time to flush the partial bytes into the .part file.
	wrapped := make(chan struct{})
	go func() {
		select {
		case <-reached:
			timer := time.NewTimer(300 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
				close(wrapped)
			case <-ctx.Done():
			}
		case <-ctx.Done():
		}
	}()
	rangesBefore := ws.Server.RangeRequests()
	_, killed, err := ws.RunCLIKilledWhen(ctx, s.cfg, nil, wrapped, "update", "--current-version", "1.0.0")
	release()
	if err != nil {
		return outcome{}, err
	}
	if !killed {
		return outcome{}, fmt.Errorf("download interruption point not reached")
	}
	if _, present, err := InstalledVersion(s.target, "directory"); err != nil || present {
		return outcome{}, fmt.Errorf("target changed before install completed: present=%v err=%v", present, err)
	}
	st, err := ws.ReadState(s.stateDir)
	if err != nil {
		return outcome{}, err
	}
	if st.Pending != nil || st.InstalledVersion == "2.0.0" {
		return outcome{}, fmt.Errorf("unexpected state after interrupted download: %+v", st)
	}
	rerun := ws.RunCLI(ctx, s.cfg, nil, "update", "--current-version", "1.0.0")
	if rerun.ExitCode != 0 {
		return outcome{}, fmt.Errorf("rerun after interrupted download failed: %s", cliFailure(rerun))
	}
	if err := CheckInstalled(s.target, "directory", "2.0.0"); err != nil {
		return outcome{}, err
	}
	ranges := ws.Server.RangeRequests() - rangesBefore
	parts, _ := filepath.Glob(filepath.Join(s.stateDir, "downloads", "*.part"))
	if len(parts) != 0 {
		return outcome{}, fmt.Errorf("partial download left behind after rerun: %v", parts)
	}
	return outcome{details: map[string]any{
		"killed":           true,
		"range_requests":   ranges,
		"rerun_installed":  "2.0.0",
		"target_untouched": true,
	}}, nil
}

func runChecksumMismatch(ctx context.Context, ws *Workspace) (outcome, error) {
	s, err := setupNetwork(ctx, ws, "checksum-mismatch", 1, 1)
	if err != nil {
		return outcome{}, err
	}
	if err := seedUpgradeMarked(ctx, ws, s); err != nil {
		return outcome{}, err
	}
	if err := ws.PublishDirectory("2.0.0", VersionFiles("2.0.0")); err != nil {
		return outcome{}, err
	}
	if err := ws.MutateManifest(func(m *manifest.Manifest) {
		m.Assets[0].SHA256 = strings.Repeat("0", 64)
	}); err != nil {
		return outcome{}, err
	}
	res := ws.RunCLI(ctx, s.cfg, nil, "update", "--current-version", "1.0.0")
	if res.ExitCode != 4 || res.Error == nil || res.Error.Code != "integrity" {
		return outcome{}, fmt.Errorf("want exit 4 integrity, got exit %d error %+v (%s)", res.ExitCode, res.Error, cliFailure(res))
	}
	if err := CheckInstalled(s.target, "directory", "1.0.0"); err != nil {
		return outcome{}, fmt.Errorf("target changed after checksum mismatch: %w", err)
	}
	st, err := ws.ReadState(s.stateDir)
	if err != nil {
		return outcome{}, err
	}
	if st.InstalledVersion != "1.0.0" || st.Pending != nil || len(st.Backups) != 0 {
		return outcome{}, fmt.Errorf("state changed after checksum mismatch: %+v", st)
	}
	if stages, _ := LeftoverStages(s.target); len(stages) != 0 {
		return outcome{}, fmt.Errorf("staging directories left behind: %v", stages)
	}
	return outcome{details: map[string]any{
		"exit_code":     res.ExitCode,
		"error_code":    res.Error.Code,
		"target_kept":   "1.0.0",
		"state_kept":    "1.0.0",
		"pending_clear": st.Pending == nil,
	}}, nil
}

func runTamperedManifest(ctx context.Context, ws *Workspace) (outcome, error) {
	s, err := setupNetwork(ctx, ws, "tampered-manifest", 1, 1)
	if err != nil {
		return outcome{}, err
	}
	if err := seedUpgradeMarked(ctx, ws, s); err != nil {
		return outcome{}, err
	}
	if err := ws.PublishDirectory("2.0.0", VersionFiles("2.0.0")); err != nil {
		return outcome{}, err
	}
	if err := ws.TamperManifest(); err != nil {
		return outcome{}, err
	}
	res := ws.RunCLI(ctx, s.cfg, nil, "update", "--current-version", "1.0.0")
	if res.ExitCode == 0 {
		return outcome{}, fmt.Errorf("tampered manifest was accepted: %s", res.Stdout)
	}
	if err := CheckInstalled(s.target, "directory", "1.0.0"); err != nil {
		return outcome{}, fmt.Errorf("target changed after tampered manifest: %w", err)
	}
	st, err := ws.ReadState(s.stateDir)
	if err != nil {
		return outcome{}, err
	}
	if st.InstalledVersion != "1.0.0" || st.Pending != nil {
		return outcome{}, fmt.Errorf("state changed after tampered manifest: %+v", st)
	}
	return outcome{details: map[string]any{
		"exit_code":   res.ExitCode,
		"error_code":  errorCode(res),
		"target_kept": "1.0.0",
	}}, nil
}

func runUnreachableSource(ctx context.Context, ws *Workspace) (outcome, error) {
	s, err := setupNetwork(ctx, ws, "unreachable-source", 1, 1)
	if err != nil {
		return outcome{}, err
	}
	if err := seedUpgradeMarked(ctx, ws, s); err != nil {
		return outcome{}, err
	}
	if err := ws.PublishDirectory("2.0.0", VersionFiles("2.0.0")); err != nil {
		return outcome{}, err
	}
	ws.Server.FailNext("/manifest.json", 10, 503)
	res := ws.RunCLI(ctx, s.cfg, nil, "update", "--current-version", "1.0.0")
	if res.ExitCode == 0 {
		return outcome{}, fmt.Errorf("unreachable source reported success")
	}
	if res.ExitCode != 3 {
		return outcome{}, fmt.Errorf("want exit 3 source/network, got %d (%s)", res.ExitCode, cliFailure(res))
	}
	if err := CheckInstalled(s.target, "directory", "1.0.0"); err != nil {
		return outcome{}, fmt.Errorf("target changed after source failure: %w", err)
	}
	st, err := ws.ReadState(s.stateDir)
	if err != nil {
		return outcome{}, err
	}
	if st.InstalledVersion != "1.0.0" || st.Pending != nil {
		return outcome{}, fmt.Errorf("state changed after source failure: %+v", st)
	}
	return outcome{details: map[string]any{
		"exit_code":   res.ExitCode,
		"error_code":  errorCode(res),
		"target_kept": "1.0.0",
	}}, nil
}

func runSnapshotManifestSwap(ctx context.Context, ws *Workspace) (outcome, error) {
	s, err := setupNetwork(ctx, ws, "snapshot-manifest", 1, 2)
	if err != nil {
		return outcome{}, err
	}
	if err := ws.PublishDirectory("2.0.0", VersionFiles("2.0.0")); err != nil {
		return outcome{}, err
	}
	u, err := wmlupdate.New(wmlupdate.Options{ConfigPath: s.cfg, CurrentVersion: "1.0.0"})
	if err != nil {
		return outcome{}, err
	}
	defer u.Close()
	update, err := u.Check(ctx)
	if err != nil {
		return outcome{}, err
	}
	if !update.Available || update.Version != "2.0.0" {
		return outcome{}, fmt.Errorf("unexpected check result: %+v", update)
	}
	if err := ws.PublishDirectory("3.0.0", VersionFiles("3.0.0")); err != nil {
		return outcome{}, err
	}
	res, err := u.Apply(ctx, update, wmlupdate.ApplyOptions{})
	if err != nil {
		return outcome{}, fmt.Errorf("apply failed: [%s] %w", wmlupdate.Code(err), err)
	}
	if res.Status != wmlupdate.StatusUpdated || res.Version != "2.0.0" {
		return outcome{}, fmt.Errorf("unexpected apply result: %+v", res)
	}
	if err := CheckInstalled(s.target, "directory", "2.0.0"); err != nil {
		return outcome{}, err
	}
	if n := ws.Server.Count("/app-3.0.0.zip"); n != 0 {
		return outcome{}, fmt.Errorf("3.0.0 artifact was downloaded %d time(s) during apply of a 2.0.0 snapshot", n)
	}
	st, err := ws.ReadState(s.stateDir)
	if err != nil {
		return outcome{}, err
	}
	if st.InstalledVersion != "2.0.0" {
		return outcome{}, fmt.Errorf("installed_version=%q, want 2.0.0", st.InstalledVersion)
	}
	return outcome{details: map[string]any{
		"checked":    "2.0.0",
		"published":  "3.0.0",
		"installed":  "2.0.0",
		"v3_fetches": 0,
	}}, nil
}

func runSwappedArtifact(ctx context.Context, ws *Workspace) (outcome, error) {
	s, err := setupNetwork(ctx, ws, "swapped-artifact", 1, 1)
	if err != nil {
		return outcome{}, err
	}
	if err := ws.PublishDirectory("2.0.0", VersionFiles("2.0.0")); err != nil {
		return outcome{}, err
	}
	u, err := wmlupdate.New(wmlupdate.Options{ConfigPath: s.cfg, CurrentVersion: "1.0.0"})
	if err != nil {
		return outcome{}, err
	}
	defer u.Close()
	update, err := u.Check(ctx)
	if err != nil {
		return outcome{}, err
	}
	if !update.Available {
		return outcome{}, fmt.Errorf("expected update availability")
	}
	if err := ws.PublishDirectory("2.0.0", VersionFiles("9.9.9")); err != nil {
		return outcome{}, err
	}
	_, err = u.Apply(ctx, update, wmlupdate.ApplyOptions{})
	if err == nil {
		return outcome{}, fmt.Errorf("apply accepted replaced artifact bytes")
	}
	if code := wmlupdate.Code(err); code != "integrity" {
		return outcome{}, fmt.Errorf("apply error code=%q, want integrity (%v)", code, err)
	}
	if _, present, err := InstalledVersion(s.target, "directory"); err != nil || present {
		return outcome{}, fmt.Errorf("target was modified after integrity failure: present=%v err=%v", present, err)
	}
	st, err := ws.ReadState(s.stateDir)
	if err != nil {
		return outcome{}, err
	}
	if st.InstalledVersion == "2.0.0" || st.Pending != nil {
		return outcome{}, fmt.Errorf("state changed after integrity failure: %+v", st)
	}
	return outcome{details: map[string]any{
		"error_code": "integrity",
		"installed":  "not modified",
	}}, nil
}

func errorCode(res CLIResult) string {
	if res.Error != nil {
		return res.Error.Code
	}
	return ""
}
