package lab

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	wmlupdate "github.com/yxxbc/wmlUpdate"
)

func suiteConcurrency(ctx context.Context, r *runner) {
	r.caseRun(ctx, "concurrency", "cli-updates-single-writer", func(c context.Context) (outcome, error) {
		return runConcurrentCLIUpdates(c, r.ws, r.opts.Quick)
	})
	r.caseRun(ctx, "concurrency", "sdk-coalesced-checks-single-request", func(c context.Context) (outcome, error) {
		return runCoalescedChecks(c, r.ws, r.opts.Quick)
	})
	r.caseRun(ctx, "concurrency", "sdk-cancel-one-waiter", func(c context.Context) (outcome, error) {
		return runCancelOneWaiter(c, r.ws)
	})
	if canTestReadOnly() {
		r.caseRun(ctx, "concurrency", "read-only-target-fails-safely", func(c context.Context) (outcome, error) {
			return runReadOnlyTarget(c, r.ws)
		})
	} else {
		r.logf("[concurrency] read-only-target-fails-safely skipped (root or unsupported platform)")
	}
}

func runConcurrentCLIUpdates(ctx context.Context, ws *Workspace, quick bool) (outcome, error) {
	dir := filepath.Join(ws.Root, "concurrency", "cli-updates")
	if err := FreshDir(dir); err != nil {
		return outcome{}, err
	}
	target := filepath.Join(dir, "app", "current")
	stateDir := filepath.Join(dir, "state")
	cfg, err := ws.WriteConfig(ConfigParams{
		Name:           "concurrency-cli-updates",
		InstallType:    "directory",
		Target:         target,
		StateDir:       stateDir,
		CurrentVersion: "1.0.0",
	})
	if err != nil {
		return outcome{}, err
	}
	if err := SeedDirectory(target, "1.0.0"); err != nil {
		return outcome{}, err
	}
	if res := ws.RunCLI(ctx, cfg, nil, "mark", "--version", "1.0.0"); res.ExitCode != 0 {
		return outcome{}, fmt.Errorf("mark: %s", cliFailure(res))
	}
	if err := ws.PublishDirectory("2.0.0", VersionFiles("2.0.0")); err != nil {
		return outcome{}, err
	}
	workers := 4
	if quick {
		workers = 2
	}
	results := make([]CLIResult, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = ws.RunCLI(ctx, cfg, nil, "update")
		}(i)
	}
	wg.Wait()
	updated := 0
	upToDate := 0
	for i, res := range results {
		if res.ExitCode != 0 {
			return outcome{}, fmt.Errorf("worker %d failed: %s", i, cliFailure(res))
		}
		status, _ := res.Result["status"].(string)
		switch status {
		case "updated":
			updated++
		case "up_to_date":
			upToDate++
		default:
			return outcome{}, fmt.Errorf("worker %d status=%q", i, status)
		}
	}
	if updated != 1 {
		return outcome{}, fmt.Errorf("updated=%d, want exactly one writer", updated)
	}
	if upToDate != workers-1 {
		return outcome{}, fmt.Errorf("up_to_date=%d, want %d", upToDate, workers-1)
	}
	if err := CheckInstalled(target, "directory", "2.0.0"); err != nil {
		return outcome{}, err
	}
	st, err := ws.ReadState(stateDir)
	if err != nil {
		return outcome{}, err
	}
	if st.InstalledVersion != "2.0.0" || st.Pending != nil {
		return outcome{}, fmt.Errorf("final state: %+v", st)
	}
	if len(st.Backups) != 1 {
		return outcome{}, fmt.Errorf("backups=%d, want 1", len(st.Backups))
	}
	stages, err := LeftoverStages(target)
	if err != nil {
		return outcome{}, err
	}
	if len(stages) != 0 {
		return outcome{}, fmt.Errorf("staging directories remain: %v", stages)
	}
	return outcome{details: map[string]any{
		"workers":    workers,
		"updated":    updated,
		"up_to_date": upToDate,
		"backups":    len(st.Backups),
	}}, nil
}

func runCoalescedChecks(ctx context.Context, ws *Workspace, quick bool) (outcome, error) {
	dir := filepath.Join(ws.Root, "concurrency", "coalesced")
	if err := FreshDir(dir); err != nil {
		return outcome{}, err
	}
	target := filepath.Join(dir, "app", "current")
	stateDir := filepath.Join(dir, "state")
	cfg, err := ws.WriteConfig(ConfigParams{
		Name:           "concurrency-coalesced",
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
	u, err := wmlupdate.New(wmlupdate.Options{
		ConfigPath:     cfg,
		CurrentVersion: "1.0.0",
		CoalesceChecks: true,
	})
	if err != nil {
		return outcome{}, err
	}
	defer u.Close()
	workers := 8
	if quick {
		workers = 4
	}
	reached, release := ws.Server.HoldNext("/manifest.json", 0)
	defer release()
	before := ws.Server.Count("/manifest.json")
	type result struct {
		update *wmlupdate.Update
		err    error
	}
	results := make([]result, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i].update, results[i].err = u.Check(ctx)
		}(i)
	}
	select {
	case <-reached:
	case <-time.After(15 * time.Second):
		return outcome{}, errors.New("timeout waiting for held manifest request")
	}
	time.Sleep(150 * time.Millisecond)
	release()
	wg.Wait()
	for i, res := range results {
		if res.err != nil {
			return outcome{}, fmt.Errorf("worker %d: %w", i, res.err)
		}
		if res.update == nil || !res.update.Available || res.update.Version != "2.0.0" {
			return outcome{}, fmt.Errorf("worker %d update=%+v", i, res.update)
		}
	}
	requests := ws.Server.Count("/manifest.json") - before
	if requests != 1 {
		return outcome{}, fmt.Errorf("manifest requests=%d, want 1 shared discovery", requests)
	}
	return outcome{details: map[string]any{
		"waiters":           workers,
		"manifest_requests": requests,
	}}, nil
}

func runCancelOneWaiter(ctx context.Context, ws *Workspace) (outcome, error) {
	dir := filepath.Join(ws.Root, "concurrency", "cancel-one")
	if err := FreshDir(dir); err != nil {
		return outcome{}, err
	}
	target := filepath.Join(dir, "app", "current")
	stateDir := filepath.Join(dir, "state")
	cfg, err := ws.WriteConfig(ConfigParams{
		Name:           "concurrency-cancel-one",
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
	u, err := wmlupdate.New(wmlupdate.Options{
		ConfigPath:     cfg,
		CurrentVersion: "1.0.0",
		CoalesceChecks: true,
	})
	if err != nil {
		return outcome{}, err
	}
	defer u.Close()
	reached, release := ws.Server.HoldNext("/manifest.json", 0)
	defer release()
	before := ws.Server.Count("/manifest.json")
	ctx1, cancel1 := context.WithCancel(ctx)
	defer cancel1()
	err1 := make(chan error, 1)
	go func() {
		_, err := u.Check(ctx1)
		err1 <- err
	}()
	select {
	case <-reached:
	case <-time.After(15 * time.Second):
		return outcome{}, errors.New("timeout waiting for held manifest request")
	}
	err2 := make(chan error, 1)
	var update2 *wmlupdate.Update
	go func() {
		var err error
		update2, err = u.Check(ctx)
		err2 <- err
	}()
	time.Sleep(150 * time.Millisecond)
	cancel1()
	if err := <-err1; err == nil || wmlupdate.Code(err) != "cancelled" {
		return outcome{}, fmt.Errorf("cancelled waiter error=%v code=%q, want cancelled", err, wmlupdate.Code(err))
	}
	release()
	if err := <-err2; err != nil {
		return outcome{}, fmt.Errorf("surviving waiter failed: %w", err)
	}
	if update2 == nil || !update2.Available {
		return outcome{}, fmt.Errorf("surviving waiter update=%+v", update2)
	}
	requests := ws.Server.Count("/manifest.json") - before
	if requests != 1 {
		return outcome{}, fmt.Errorf("manifest requests=%d, want 1 shared discovery", requests)
	}
	return outcome{details: map[string]any{
		"cancelled_code":     "cancelled",
		"survivor_available": true,
		"manifest_requests":  requests,
	}}, nil
}

func runReadOnlyTarget(ctx context.Context, ws *Workspace) (outcome, error) {
	dir := filepath.Join(ws.Root, "concurrency", "read-only")
	if err := FreshDir(dir); err != nil {
		return outcome{}, err
	}
	target := filepath.Join(dir, "app", "current")
	stateDir := filepath.Join(dir, "state")
	cfg, err := ws.WriteConfig(ConfigParams{
		Name:           "concurrency-read-only",
		InstallType:    "directory",
		Target:         target,
		StateDir:       stateDir,
		CurrentVersion: "1.0.0",
		Retries:        1,
	})
	if err != nil {
		return outcome{}, err
	}
	if err := SeedDirectory(target, "1.0.0"); err != nil {
		return outcome{}, err
	}
	if res := ws.RunCLI(ctx, cfg, nil, "mark", "--version", "1.0.0"); res.ExitCode != 0 {
		return outcome{}, fmt.Errorf("mark: %s", cliFailure(res))
	}
	if err := ws.PublishDirectory("2.0.0", VersionFiles("2.0.0")); err != nil {
		return outcome{}, err
	}
	parent := filepath.Dir(target)
	if err := os.Chmod(parent, 0o555); err != nil {
		return outcome{}, err
	}
	defer os.Chmod(parent, 0o755)
	res := ws.RunCLI(ctx, cfg, nil, "update", "--current-version", "1.0.0")
	if res.ExitCode == 0 {
		return outcome{}, fmt.Errorf("update succeeded on a read-only target")
	}
	if res.ExitCode != 5 {
		return outcome{}, fmt.Errorf("want exit 5 install, got %d (%s)", res.ExitCode, cliFailure(res))
	}
	_ = os.Chmod(parent, 0o755)
	if err := CheckInstalled(target, "directory", "1.0.0"); err != nil {
		return outcome{}, fmt.Errorf("old target damaged: %w", err)
	}
	st, err := ws.ReadState(stateDir)
	if err != nil {
		return outcome{}, err
	}
	if st.InstalledVersion != "1.0.0" || st.Pending != nil {
		return outcome{}, fmt.Errorf("state changed on read-only failure: %+v", st)
	}
	if stages, _ := LeftoverStages(target); len(stages) != 0 {
		return outcome{}, fmt.Errorf("staging directories remain: %v", stages)
	}
	return outcome{details: map[string]any{
		"exit_code":   res.ExitCode,
		"error_code":  errorCode(res),
		"target_kept": "1.0.0",
	}}, nil
}
