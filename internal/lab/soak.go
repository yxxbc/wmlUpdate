package lab

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"time"

	wmlupdate "github.com/yxxbc/wmlUpdate"
)

func suiteSoak(ctx context.Context, r *runner) {
	r.caseRun(ctx, "soak", "repeated-checks-resource-profile", func(c context.Context) (outcome, error) {
		return runRepeatedChecks(c, r.ws, r.opts.SoakChecks)
	})
	r.caseRun(ctx, "soak", "update-rollback-cycles", func(c context.Context) (outcome, error) {
		return runUpdateRollbackCycles(c, r.ws, r.opts.SoakCycles)
	})
	r.caseRun(ctx, "soak", "backup-retention-bounded", func(c context.Context) (outcome, error) {
		rounds := 8
		if r.opts.Quick {
			rounds = 4
		}
		return runBackupRetention(c, r.ws, rounds)
	})
}

func runRepeatedChecks(ctx context.Context, ws *Workspace, checks int) (outcome, error) {
	dir := filepath.Join(ws.Root, "soak", "repeated-checks")
	if err := FreshDir(dir); err != nil {
		return outcome{}, err
	}
	target := filepath.Join(dir, "app", "current")
	stateDir := filepath.Join(dir, "state")
	cfg, err := ws.WriteConfig(ConfigParams{
		Name:           "soak-repeated-checks",
		InstallType:    "directory",
		Target:         target,
		StateDir:       stateDir,
		CurrentVersion: "1.0.0",
		Retries:        1,
	})
	if err != nil {
		return outcome{}, err
	}
	if err := ws.PublishDirectory("2.0.0", VersionFiles("2.0.0")); err != nil {
		return outcome{}, err
	}
	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	goroutinesBefore := runtime.NumGoroutine()
	fdsBefore := countFDs()
	manifestBefore := ws.Server.Count("/manifest.json")
	notModifiedBefore := ws.Server.NotModified()

	u, err := wmlupdate.New(wmlupdate.Options{ConfigPath: cfg, CurrentVersion: "1.0.0"})
	if err != nil {
		return outcome{}, err
	}
	durations := make([]time.Duration, 0, checks)
	started := time.Now()
	for i := 0; i < checks; i++ {
		start := time.Now()
		update, err := u.Check(ctx)
		durations = append(durations, time.Since(start))
		if err != nil {
			u.Close()
			return outcome{}, fmt.Errorf("check %d failed: [%s] %w", i+1, wmlupdate.Code(err), err)
		}
		if update == nil || !update.Available || update.Version != "2.0.0" {
			u.Close()
			return outcome{}, fmt.Errorf("check %d returned %+v", i+1, update)
		}
	}
	elapsed := time.Since(started)
	u.Close()
	time.Sleep(100 * time.Millisecond)
	runtime.GC()
	var memAfter runtime.MemStats
	runtime.ReadMemStats(&memAfter)
	goroutinesAfter := runtime.NumGoroutine()
	fdsAfter := countFDs()

	manifestRequests := ws.Server.Count("/manifest.json") - manifestBefore
	notModified := ws.Server.NotModified() - notModifiedBefore
	maxDelta := goroutinesBefore + 4
	if goroutinesAfter > maxDelta {
		return outcome{}, fmt.Errorf("goroutines leaked: before=%d after=%d", goroutinesBefore, goroutinesAfter)
	}
	if fdsBefore > 0 && fdsAfter > fdsBefore+8 {
		return outcome{}, fmt.Errorf("file descriptors grew: before=%d after=%d", fdsBefore, fdsAfter)
	}
	if checks > 1 && notModified == 0 {
		return outcome{}, fmt.Errorf("metadata cache did not produce a 304 across %d checks", checks)
	}
	var heapGrowth int64
	if memAfter.HeapAlloc > memBefore.HeapAlloc {
		heapGrowth = int64(memAfter.HeapAlloc - memBefore.HeapAlloc)
	}
	return outcome{
		details: map[string]any{
			"checks":            checks,
			"total_ms":          elapsed.Milliseconds(),
			"p50_ms":            percentile(durations, 0.50).Milliseconds(),
			"p95_ms":            percentile(durations, 0.95).Milliseconds(),
			"max_ms":            percentile(durations, 1).Milliseconds(),
			"manifest_requests": manifestRequests,
			"not_modified_304":  notModified,
			"goroutines_before": goroutinesBefore,
			"goroutines_after":  goroutinesAfter,
			"fds_before":        fdsBefore,
			"fds_after":         fdsAfter,
			"heap_alloc_bytes":  memAfter.HeapAlloc,
			"heap_growth_bytes": heapGrowth,
		},
		notes: []string{"latency is loopback-only and does not model public network conditions"},
	}, nil
}

func runUpdateRollbackCycles(ctx context.Context, ws *Workspace, cycles int) (outcome, error) {
	dir := filepath.Join(ws.Root, "soak", "update-rollback")
	if err := FreshDir(dir); err != nil {
		return outcome{}, err
	}
	target := filepath.Join(dir, "app", "current")
	stateDir := filepath.Join(dir, "state")
	cfg, err := ws.WriteConfig(ConfigParams{
		Name:           "soak-update-rollback",
		InstallType:    "directory",
		Target:         target,
		StateDir:       stateDir,
		CurrentVersion: "1.0.0",
		Retries:        2,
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
	durations := make([]time.Duration, 0, cycles)
	var firstFiles int
	var firstBytes int64
	for i := 0; i < cycles; i++ {
		start := time.Now()
		up := ws.RunCLI(ctx, cfg, nil, "update")
		if up.ExitCode != 0 {
			return outcome{}, fmt.Errorf("cycle %d update: %s", i+1, cliFailure(up))
		}
		if status, _ := up.Result["status"].(string); status != "updated" {
			return outcome{}, fmt.Errorf("cycle %d update status=%q", i+1, status)
		}
		if err := CheckInstalled(target, "directory", "2.0.0"); err != nil {
			return outcome{}, fmt.Errorf("cycle %d: %w", i+1, err)
		}
		st, err := ws.ReadState(stateDir)
		if err != nil {
			return outcome{}, err
		}
		if st.InstalledVersion != "2.0.0" || st.Pending != nil || len(st.Backups) != 1 {
			return outcome{}, fmt.Errorf("cycle %d update state: %+v", i+1, st)
		}
		rb := ws.RunCLI(ctx, cfg, nil, "rollback")
		if rb.ExitCode != 0 {
			return outcome{}, fmt.Errorf("cycle %d rollback: %s", i+1, cliFailure(rb))
		}
		if status, _ := rb.Result["status"].(string); status != "rolled_back" {
			return outcome{}, fmt.Errorf("cycle %d rollback status=%q", i+1, status)
		}
		if err := CheckInstalled(target, "directory", "1.0.0"); err != nil {
			return outcome{}, fmt.Errorf("cycle %d rollback: %w", i+1, err)
		}
		st, err = ws.ReadState(stateDir)
		if err != nil {
			return outcome{}, err
		}
		if st.InstalledVersion != "1.0.0" || st.Pending != nil || len(st.Backups) != 0 {
			return outcome{}, fmt.Errorf("cycle %d rollback state: %+v", i+1, st)
		}
		if backups, _ := BackupDirs(target); len(backups) != 0 {
			return outcome{}, fmt.Errorf("cycle %d backup directories remain: %v", i+1, backups)
		}
		if stages, _ := LeftoverStages(target); len(stages) != 0 {
			return outcome{}, fmt.Errorf("cycle %d staging directories remain: %v", i+1, stages)
		}
		durations = append(durations, time.Since(start))
		if i == 0 {
			firstFiles, firstBytes, err = DirStats(stateDir)
			if err != nil {
				return outcome{}, err
			}
		}
	}
	finalFiles, finalBytes, err := DirStats(stateDir)
	if err != nil {
		return outcome{}, err
	}
	if finalFiles > firstFiles+2 || finalBytes > firstBytes+4096 {
		return outcome{}, fmt.Errorf("state directory grew across cycles: files %d->%d bytes %d->%d", firstFiles, finalFiles, firstBytes, finalBytes)
	}
	downloads, _ := os.ReadDir(filepath.Join(stateDir, "downloads"))
	return outcome{
		details: map[string]any{
			"cycles":      cycles,
			"total_ms":    sumDuration(durations).Milliseconds(),
			"p50_ms":      percentile(durations, 0.50).Milliseconds(),
			"p95_ms":      percentile(durations, 0.95).Milliseconds(),
			"cache_files": len(downloads),
			"state_files": finalFiles,
			"state_bytes": finalBytes,
		},
		notes: []string{"each cycle is two CLI processes: update then rollback"},
	}, nil
}

func runBackupRetention(ctx context.Context, ws *Workspace, rounds int) (outcome, error) {
	dir := filepath.Join(ws.Root, "soak", "backup-retention")
	if err := FreshDir(dir); err != nil {
		return outcome{}, err
	}
	target := filepath.Join(dir, "app", "current")
	stateDir := filepath.Join(dir, "state")
	cfg, err := ws.WriteConfig(ConfigParams{
		Name:           "soak-backup-retention",
		InstallType:    "directory",
		Target:         target,
		StateDir:       stateDir,
		CurrentVersion: "1.0.0",
		KeepBackups:    2,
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
	var latest string
	for i := 0; i < rounds; i++ {
		version := fmt.Sprintf("2.0.%d", i)
		if err := ws.PublishDirectory(version, VersionFiles(version)); err != nil {
			return outcome{}, err
		}
		res := ws.RunCLI(ctx, cfg, nil, "update")
		if res.ExitCode != 0 {
			return outcome{}, fmt.Errorf("round %d update to %s: %s", i+1, version, cliFailure(res))
		}
		if err := CheckInstalled(target, "directory", version); err != nil {
			return outcome{}, err
		}
		st, err := ws.ReadState(stateDir)
		if err != nil {
			return outcome{}, err
		}
		wantBackups := i + 1
		if wantBackups > 2 {
			wantBackups = 2
		}
		if len(st.Backups) != wantBackups {
			return outcome{}, fmt.Errorf("round %d backups=%d, want %d", i+1, len(st.Backups), wantBackups)
		}
		backupDirs, err := BackupDirs(target)
		if err != nil {
			return outcome{}, err
		}
		if len(backupDirs) != wantBackups {
			return outcome{}, fmt.Errorf("round %d on-disk backup dirs=%d, want %d (%v)", i+1, len(backupDirs), wantBackups, backupDirs)
		}
		for _, b := range st.Backups {
			if _, err := os.Stat(b.Path); err != nil {
				return outcome{}, fmt.Errorf("round %d recorded backup missing: %v", i+1, err)
			}
		}
		if stages, _ := LeftoverStages(target); len(stages) != 0 {
			return outcome{}, fmt.Errorf("round %d staging directories remain: %v", i+1, stages)
		}
		latest = version
	}
	return outcome{details: map[string]any{
		"rounds":            rounds,
		"keep_backups":      2,
		"final_version":     latest,
		"final_backup_dirs": 2,
	}}, nil
}

func percentile(values []time.Duration, p float64) time.Duration {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func sumDuration(values []time.Duration) time.Duration {
	var total time.Duration
	for _, v := range values {
		total += v
	}
	return total
}

func countFDs() int {
	for _, dir := range []string{"/proc/self/fd", "/dev/fd"} {
		if entries, err := os.ReadDir(dir); err == nil {
			return len(entries)
		}
	}
	return -1
}
