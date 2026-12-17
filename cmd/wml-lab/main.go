// Command wml-lab runs the WML Update stability laboratory: real child
// processes killed at transaction boundaries, injectable network faults,
// concurrent CLI/SDK operations and long-running check/update/rollback cycles.
//
//	go run ./cmd/wml-lab --quick
//	go run ./cmd/wml-lab --suite interrupt --keep
//	go run ./cmd/wml-lab --json --report lab-report.json
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/lab"
)

func main() {
	var (
		quick      bool
		keep       bool
		workDir    string
		binaryPath string
		suites     string
		soakChecks int
		soakCycles int
		timeout    time.Duration
		jsonOut    bool
		reportPath string
		quiet      bool
	)
	flag.BoolVar(&quick, "quick", false, "shorter matrix and smaller soak counts for local/CI smoke runs")
	flag.BoolVar(&keep, "keep", false, "keep the temporary workspace for inspection")
	flag.StringVar(&workDir, "work-dir", "", "use this workspace directory instead of a temporary one (kept)")
	flag.StringVar(&binaryPath, "binary", "", "use an existing binary built with -tags wmlab")
	flag.StringVar(&suites, "suite", "all", "comma-separated suites: all, ecosystem, interrupt, network, concurrency, soak")
	flag.IntVar(&soakChecks, "soak-checks", 0, "number of repeated checks (default quick=200, full=2000)")
	flag.IntVar(&soakCycles, "soak-cycles", 0, "number of update/rollback cycles (default quick=4, full=30)")
	flag.DurationVar(&timeout, "timeout", 2*time.Minute, "per-scenario timeout")
	flag.BoolVar(&jsonOut, "json", false, "print the full JSON report to stdout")
	flag.StringVar(&reportPath, "report", "", "write the JSON report to this file")
	flag.BoolVar(&quiet, "quiet", false, "suppress per-scenario progress on stderr")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	report, err := lab.Run(ctx, lab.Options{
		Quick:      quick,
		Keep:       keep,
		WorkDir:    workDir,
		Binary:     binaryPath,
		Suites:     []string{suites},
		SoakChecks: soakChecks,
		SoakCycles: soakCycles,
		Timeout:    timeout,
		Progress: func(line string) {
			if !quiet {
				fmt.Fprintln(os.Stderr, line)
			}
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "wml-lab: %v\n", err)
		os.Exit(2)
	}
	if reportPath != "" {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "wml-lab: encode report: %v\n", err)
			os.Exit(2)
		}
		if err := os.WriteFile(reportPath, append(data, '\n'), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "wml-lab: write report: %v\n", err)
			os.Exit(2)
		}
	}
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(os.Stderr, "wml-lab: write stdout report: %v\n", err)
			os.Exit(2)
		}
	} else {
		printReport(report)
	}
	if ctx.Err() != nil {
		fmt.Fprintln(os.Stderr, "wml-lab: cancelled")
		os.Exit(130)
	}
	if report.Failed > 0 {
		os.Exit(1)
	}
}

func printReport(r *lab.Report) {
	fmt.Printf("WML stability lab · %s · quick=%v · %s\n", r.Platform, r.Quick, r.StartedAt)
	for _, res := range r.Results {
		line := fmt.Sprintf("%-4s %-12s %-42s %5dms", statusLabel(res.Status), res.Suite, res.Name, res.DurationMS)
		if res.Error != "" {
			line += "  " + res.Error
		}
		fmt.Println(line)
	}
	fmt.Printf("\nsummary: %d passed, %d failed, %d skipped in %dms\n",
		r.Passed, r.Failed, r.Skipped, r.DurationMS)
	if r.WorkDir != "" {
		fmt.Printf("workspace kept: %s\n", r.WorkDir)
	}
}

func statusLabel(status string) string {
	switch status {
	case "pass":
		return "PASS"
	case "skip":
		return "SKIP"
	default:
		return "FAIL"
	}
}
