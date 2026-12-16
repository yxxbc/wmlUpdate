// Command go-host demonstrates a host-owned update integration for Go apps.
//
// Copy the parts your application needs: reuse one Updater, schedule checks
// from the host, marshal SDK events to the UI loop, ask for consent, and exit
// promptly after a Windows deferred apply. The library never starts a
// background updater or restarts the process itself.
//
// Usage:
//
//	go run ./examples/go-host -- --config updater.json --current-version 1.4.2
//	go run ./examples/go-host -- --config updater.json --current-version 1.4.2 --interval 6h --auto-approve
//	go run ./examples/go-host -- --config updater.json --current-version 1.4.2 --interval 0 --auto-approve
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"time"

	wmlupdate "github.com/yxxbc/wmlUpdate"
)

var errDeferred = errors.New("deferred apply scheduled; exit promptly so the helper can install")

// ui bridges SDK callbacks to one UI consumer. Callbacks must return quickly;
// non-blocking progress sends drop superseded frames when the buffer is full.
type ui struct {
	out    io.Writer
	events chan wmlupdate.Event
	done   chan struct{}
}

func newUI(ctx context.Context, out io.Writer) *ui {
	u := &ui{out: out, events: make(chan wmlupdate.Event, 64), done: make(chan struct{})}
	go func() {
		defer close(u.done)
		lastPercent := -1
		for {
			select {
			case <-ctx.Done():
				return
			case e := <-u.events:
				switch e.Type {
				case wmlupdate.EventProgress:
					if e.Phase != "download" {
						continue
					}
					percent := int(e.Percent)
					if percent == lastPercent {
						continue
					}
					lastPercent = percent
					fmt.Fprintf(u.out, "download: %d%%\n", percent)
				case wmlupdate.EventWarning:
					fmt.Fprintf(u.out, "warning: %s\n", e.Message)
				case wmlupdate.EventLog:
					fmt.Fprintf(u.out, "[%s] %s\n", e.Phase, e.Message)
				}
			}
		}
	}()
	return u
}

func (u *ui) emit(e wmlupdate.Event) {
	if e.Type == wmlupdate.EventProgress {
		select {
		case u.events <- e:
		default:
		}
		return
	}
	select {
	case u.events <- e:
	case <-u.done:
	}
}

func main() {
	var (
		configPath  string
		current     string
		interval    time.Duration
		autoApprove bool
	)
	flag.StringVar(&configPath, "config", "", "path to updater.json")
	flag.StringVar(&current, "current-version", "", "version of the running application")
	flag.DurationVar(&interval, "interval", 6*time.Hour, "host check interval; 0 checks once")
	flag.BoolVar(&autoApprove, "auto-approve", false, "apply without an interactive prompt (services and demos)")
	flag.Parse()

	if configPath == "" || current == "" || interval < 0 {
		flag.Usage()
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	events := newUI(ctx, os.Stdout)
	updater, err := wmlupdate.New(wmlupdate.Options{
		ConfigPath:     configPath,
		CurrentVersion: current,
		CoalesceChecks: true,
		Events:         events.emit,
	})
	if err != nil {
		fail(err)
	}
	defer updater.Close()

	stdin := bufio.NewReader(os.Stdin)
	approve := func(update *wmlupdate.Update) bool {
		return autoApprove || confirm(stdin, os.Stdout, update)
	}
	h := &host{updater: updater, ui: events, interval: interval, approve: approve}
	if err := h.run(ctx); err != nil && !errors.Is(err, errDeferred) {
		if ctx.Err() != nil {
			fmt.Fprintln(os.Stderr, "update cancelled")
			os.Exit(130)
		}
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "update failed [%s]: %v\n", wmlupdate.Code(err), err)
	os.Exit(1)
}

func confirm(stdin *bufio.Reader, out io.Writer, update *wmlupdate.Update) bool {
	fmt.Fprintf(out, "\nupdate available: %s -> %s\n", update.CurrentVersion, update.Version)
	if update.Mandatory {
		fmt.Fprintln(out, "this update is marked mandatory")
	}
	if update.Notes != "" {
		fmt.Fprintf(out, "%s\n", strings.TrimSpace(update.Notes))
	}
	fmt.Fprint(out, "install now? [y/N]: ")
	line, _ := stdin.ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	default:
		return false
	}
}

type host struct {
	updater  *wmlupdate.Updater
	ui       *ui
	interval time.Duration
	approve  func(*wmlupdate.Update) bool
}

func (h *host) run(ctx context.Context) error {
	if err := h.checkOnce(ctx); err != nil {
		return err
	}
	if h.interval == 0 {
		return nil
	}
	ticker := time.NewTicker(h.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := h.checkOnce(ctx); err != nil {
				if errors.Is(err, errDeferred) {
					return err
				}
				if ctx.Err() != nil {
					return nil
				}
				fmt.Fprintf(h.ui.out, "update check failed [%s]: %v\n", wmlupdate.Code(err), err)
			}
		}
	}
}

func (h *host) checkOnce(ctx context.Context) error {
	update, err := h.updater.Check(ctx)
	if err != nil {
		return err
	}
	if !update.Available {
		fmt.Fprintf(h.ui.out, "up to date: %s\n", update.CurrentVersion)
		return nil
	}
	if !h.approve(update) {
		fmt.Fprintf(h.ui.out, "update %s postponed\n", update.Version)
		return nil
	}

	opts := wmlupdate.ApplyOptions{}
	if runtime.GOOS == "windows" {
		opts.Defer = true
		opts.WaitPIDs = []int{os.Getpid()}
	}
	result, err := h.updater.Apply(ctx, update, opts)
	if err != nil {
		return err
	}
	switch result.Status {
	case wmlupdate.StatusUpdated:
		fmt.Fprintf(h.ui.out, "installed %s -> %s; restart when convenient\n", result.PreviousVersion, result.Version)
	case wmlupdate.StatusApplyScheduled:
		fmt.Fprintf(h.ui.out, "staged %s; exit now so the helper can install it\n", result.Version)
		return errDeferred
	case wmlupdate.StatusDownloaded:
		fmt.Fprintf(h.ui.out, "verified artifact ready at %s\n", result.ArtifactPath)
	default:
		fmt.Fprintf(h.ui.out, "apply finished with status %s\n", result.Status)
	}
	return nil
}
