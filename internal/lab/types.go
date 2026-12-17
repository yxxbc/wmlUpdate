// Package lab builds and drives the WML Update stability laboratory. It uses
// real child processes, real Ed25519-signed feeds and a real loopback HTTP
// server, and only uses the wmlab build tag to pause at transaction boundaries.
package lab

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"
)

// SchemaVersion is the report schema version.
const SchemaVersion = 1

// AllSuites lists every suite in default execution order.
var AllSuites = []string{"ecosystem", "interrupt", "network", "concurrency", "soak"}

// Options controls a lab run.
type Options struct {
	Quick      bool
	Keep       bool
	WorkDir    string
	Binary     string
	ReportPath string
	Suites     []string
	SoakChecks int
	SoakCycles int
	Verbose    bool
	Timeout    time.Duration
	Progress   func(string)
}

// Result is the outcome of one scenario.
type Result struct {
	Suite      string         `json:"suite"`
	Name       string         `json:"name"`
	Status     string         `json:"status"`
	DurationMS int64          `json:"duration_ms"`
	Details    map[string]any `json:"details,omitempty"`
	Notes      []string       `json:"notes,omitempty"`
	Error      string         `json:"error,omitempty"`
}

// Report is the machine-readable output of a lab run.
type Report struct {
	SchemaVersion int      `json:"schema_version"`
	Lab           string   `json:"lab"`
	StartedAt     string   `json:"started_at"`
	DurationMS    int64    `json:"duration_ms"`
	Platform      string   `json:"platform"`
	GoVersion     string   `json:"go_version"`
	Quick         bool     `json:"quick"`
	WorkDir       string   `json:"work_dir,omitempty"`
	Suites        []string `json:"suites"`
	Passed        int      `json:"passed"`
	Failed        int      `json:"failed"`
	Skipped       int      `json:"skipped"`
	Results       []Result `json:"results"`
}

type outcome struct {
	details map[string]any
	notes   []string
}

var errSkip = errors.New("skipped")

func skipf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errSkip, fmt.Sprintf(format, args...))
}

type runner struct {
	opts      Options
	ws        *Workspace
	report    *Report
	cancelled bool
}

func normalizeOptions(opts Options) Options {
	if opts.Timeout <= 0 {
		opts.Timeout = 2 * time.Minute
	}
	if opts.SoakChecks <= 0 {
		if opts.Quick {
			opts.SoakChecks = 200
		} else {
			opts.SoakChecks = 2000
		}
	}
	if opts.SoakCycles <= 0 {
		if opts.Quick {
			opts.SoakCycles = 4
		} else {
			opts.SoakCycles = 30
		}
	}
	if len(opts.Suites) == 0 {
		opts.Suites = append([]string(nil), AllSuites...)
	}
	return opts
}

func resolveSuites(requested []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, item := range requested {
		for _, name := range strings.Split(item, ",") {
			name = strings.ToLower(strings.TrimSpace(name))
			if name == "" {
				continue
			}
			if name == "all" {
				for _, s := range AllSuites {
					if !seen[s] {
						seen[s] = true
						out = append(out, s)
					}
				}
				continue
			}
			known := false
			for _, s := range AllSuites {
				if s == name {
					known = true
					break
				}
			}
			if !known {
				return nil, fmt.Errorf("unknown suite %q (available: %s)", name, strings.Join(AllSuites, ", "))
			}
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no lab suites selected")
	}
	return out, nil
}

// Run executes the selected suites.
func Run(ctx context.Context, opts Options) (*Report, error) {
	opts = normalizeOptions(opts)
	suites, err := resolveSuites(opts.Suites)
	if err != nil {
		return nil, err
	}
	started := time.Now().UTC()
	ws, err := NewWorkspace(ctx, opts)
	if err != nil {
		return nil, err
	}
	defer ws.Close()

	report := &Report{
		SchemaVersion: SchemaVersion,
		Lab:           "wml-lab",
		StartedAt:     started.Format(time.RFC3339),
		Platform:      runtime.GOOS + "/" + runtime.GOARCH,
		GoVersion:     runtime.Version(),
		Quick:         opts.Quick,
		Suites:        suites,
	}
	if opts.Keep {
		report.WorkDir = ws.Root
	}
	r := &runner{opts: opts, ws: ws, report: report}
	for _, suite := range suites {
		if r.cancelled || ctx.Err() != nil {
			break
		}
		switch suite {
		case "ecosystem":
			r.runSuite(ctx, "ecosystem", suiteEcosystem)
		case "interrupt":
			r.runSuite(ctx, "interrupt", suiteInterrupt)
		case "network":
			r.runSuite(ctx, "network", suiteNetwork)
		case "concurrency":
			r.runSuite(ctx, "concurrency", suiteConcurrency)
		case "soak":
			r.runSuite(ctx, "soak", suiteSoak)
		}
	}
	report.DurationMS = time.Since(started).Milliseconds()
	return report, nil
}

func (r *runner) logf(format string, args ...any) {
	if r.opts.Progress != nil {
		r.opts.Progress(fmt.Sprintf(format, args...))
	}
}

func (r *runner) runSuite(ctx context.Context, suite string, fn func(context.Context, *runner)) {
	r.logf("suite %s: starting", suite)
	fn(ctx, r)
}

func (r *runner) caseRun(ctx context.Context, suite, name string, fn func(context.Context) (outcome, error)) {
	if r.cancelled || ctx.Err() != nil {
		r.cancelled = true
		return
	}
	r.logf("[%s] %s ...", suite, name)
	r.ws.Server.ResetChaos()
	started := time.Now()
	caseCtx, cancel := context.WithTimeout(ctx, r.opts.Timeout)
	defer cancel()
	var out outcome
	var err error
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				err = fmt.Errorf("panic: %v", rec)
			}
		}()
		out, err = fn(caseCtx)
	}()
	r.ws.Server.ResetChaos()
	if ctx.Err() != nil {
		r.cancelled = true
	}
	res := Result{
		Suite:      suite,
		Name:       name,
		DurationMS: time.Since(started).Milliseconds(),
		Details:    out.details,
		Notes:      out.notes,
	}
	switch {
	case err == nil:
		res.Status = "pass"
		r.report.Passed++
	case errors.Is(err, errSkip):
		res.Status = "skip"
		res.Error = strings.TrimPrefix(err.Error(), errSkip.Error()+": ")
		r.report.Skipped++
	default:
		res.Status = "fail"
		res.Error = err.Error()
		r.report.Failed++
	}
	r.report.Results = append(r.report.Results, res)
	if res.Status == "fail" {
		r.logf("[%s] %s FAIL: %s", suite, name, res.Error)
	} else {
		r.logf("[%s] %s %s (%dms)", suite, name, res.Status, res.DurationMS)
	}
}
