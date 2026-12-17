// Command main is a minimal Go host used by the WML Showcase.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"

	wmlupdate "github.com/yxxbc/wmlUpdate"
)

func main() {
	configPath := flag.String("config", "", "path to updater.json")
	current := flag.String("current-version", "", "version of the running application")
	flag.Parse()
	if *configPath == "" || *current == "" {
		fmt.Fprintln(os.Stderr, "usage: showcase-go --config updater.json --current-version 1.0.0")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	u, err := wmlupdate.New(wmlupdate.Options{ConfigPath: *configPath, CurrentVersion: *current})
	if err != nil {
		fail(err)
	}
	defer u.Close()

	update, err := u.Check(ctx)
	if err != nil {
		fail(err)
	}
	fmt.Printf("check: %s -> %s (available=%v)\n", update.CurrentVersion, update.Version, update.Available)
	if !update.Available {
		fmt.Println("up to date")
		return
	}
	result, err := u.Apply(ctx, update, wmlupdate.ApplyOptions{})
	if err != nil {
		fail(err)
	}
	fmt.Printf("apply: %s -> %s (%s)\n", result.PreviousVersion, result.Version, result.Status)
	fmt.Printf("installed: %s\n", result.Version)
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "error [%s]: %v\n", wmlupdate.Code(err), err)
	os.Exit(1)
}
