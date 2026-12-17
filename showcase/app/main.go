package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "__fault_install" {
		if len(os.Args) < 4 {
			fmt.Fprintln(os.Stderr, "invalid __fault_install arguments")
			os.Exit(2)
		}
		runFaultInstall(os.Args[2], os.Args[3])
		os.Exit(1)
	}

	var (
		addr     string
		scenario string
		noOpen   bool
		keep     bool
	)
	flag.StringVar(&addr, "addr", "127.0.0.1:0", "loopback listen address")
	flag.StringVar(&scenario, "scenario", "normal", "initial demo scenario id")
	flag.BoolVar(&noOpen, "no-open", false, "do not open the browser automatically")
	flag.BoolVar(&keep, "keep", false, "keep the temporary workspace after exit")
	flag.Parse()

	if err := validateListenAddr(addr); err != nil {
		fatal(err)
	}
	if _, ok := scenarioByID(scenario); !ok {
		fmt.Fprintf(os.Stderr, "wml-showcase: unknown scenario %q (available: %v)\n", scenario, scenarioIDs())
		os.Exit(2)
	}

	root, err := os.MkdirTemp("", "wml-showcase-app-*")
	if err != nil {
		fatal(err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(root)
		} else if keep {
			fmt.Printf("保留工作目录: %s\n", root)
		}
	}()

	ws, err := NewWorkspace(root, WorkspaceOptions{
		PayloadSize:   defaultPayloadSize,
		ThrottleBytes: defaultThrottleBps,
	})
	if err != nil {
		fatal(err)
	}
	feedSrv, feedBase, err := StartFeedServer(ws)
	if err != nil {
		fatal(err)
	}
	ws.FeedBaseURL = feedBase

	ctrl, err := NewController(ws, scenario)
	if err != nil {
		_ = feedSrv.Close()
		fatal(err)
	}
	sched := NewScheduler(ctrl, ws.Channel)
	ctrl.SetScheduler(sched)

	token, err := newToken()
	if err != nil {
		sched.Close()
		ctrl.Close()
		_ = feedSrv.Close()
		fatal(err)
	}
	ui := NewServer(ctrl, sched, ws, token)

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		sched.Close()
		ctrl.Close()
		_ = feedSrv.Close()
		fatal(err)
	}
	httpSrv := &http.Server{
		Handler:           ui.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	host := ln.Addr().String()
	url := fmt.Sprintf("http://%s/?token=%s", host, token)
	fmt.Println("WML Showcase · 交互演示应用")
	fmt.Printf("地址: %s\n", url)
	fmt.Printf("场景: %s（%s）\n", scenario, mustScenarioTitle(scenario))
	fmt.Printf("工作目录: %s\n", root)
	fmt.Println("按 Ctrl+C 结束；临时工作目录会自动清理（-keep 可保留）")
	if !noOpen {
		if err := openBrowser(url); err != nil {
			fmt.Fprintf(os.Stderr, "无法自动打开浏览器: %v（请手动打开上方地址）\n", err)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var fatalErr error
	select {
	case <-ctx.Done():
		fmt.Println("\n正在停止演示…")
	case err := <-serveErr:
		fatalErr = err
	}

	// Close active UI connections without waiting for SSE streams, then stop
	// scheduled work and cancel in-flight SDK calls.
	sched.Close()
	_ = httpSrv.Close()
	ctrl.Close()
	_ = feedSrv.Close()
	if fatalErr != nil {
		if keep {
			cleanup = false
			fmt.Printf("保留工作目录: %s\n", root)
		} else {
			_ = os.RemoveAll(root)
			cleanup = false
		}
		fmt.Fprintf(os.Stderr, "wml-showcase: UI server: %v\n", fatalErr)
		os.Exit(2)
	}
	cleanup = !keep
}

func validateListenAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid -addr %q: %w", addr, err)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("refusing to bind non-loopback address %q; WML Showcase is a loopback demo", addr)
	}
	return nil
}

func mustScenarioTitle(id string) string {
	if sc, ok := scenarioByID(id); ok {
		return sc.Title
	}
	return id
}

func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	return cmd.Start()
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "wml-showcase: %v\n", err)
	os.Exit(2)
}
