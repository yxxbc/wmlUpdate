package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Never search the host application's PATH or run commands from configuration.
// Only query local file ownership, not remote package indexes.
type ownerQuery struct {
	name, binary string
	args         []string
}

var linuxQueries = []ownerQuery{
	{"dpkg", "/usr/bin/dpkg-query", []string{"-S"}},
	{"RPM", "/usr/bin/rpm", []string{"-qf"}},
	{"pacman", "/usr/bin/pacman", []string{"-Qo"}},
	{"apk", "/sbin/apk", []string{"info", "--who-owns"}},
	{"XBPS", "/usr/bin/xbps-query", []string{"-o"}},
}

func linuxOwner(ctx context.Context, paths []string, query func(context.Context, ownerQuery, string) (bool, error)) (string, error) {
	// A cold dpkg database can take several seconds to scan. Bound the
	// entire probe sequence, respecting any shorter host deadline.
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for _, p := range paths {
		// Some queries accept glob patterns. Do not interpret a filename as a pattern.
		if !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "*?[]\\") {
			continue
		}
		for _, q := range linuxQueries {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			found, err := query(ctx, q, p)
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			if err != nil {
				return "", fmt.Errorf("%s ownership: %w", q.name, err)
			}
			if found {
				return q.name, nil
			}
		}
	}
	return "", nil
}

// Some tools can exit successfully without a match. Discard package data.
type hasOutput bool

func (b *hasOutput) Write(p []byte) (int, error) {
	if len(p) > 0 {
		*b = true
	}
	return len(p), nil
}

func queryOwnership(ctx context.Context, q ownerQuery, target string) (bool, error) {
	cmd := exec.CommandContext(ctx, q.binary, append(q.args, target)...)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "HOME=/"}
	var output hasOutput
	cmd.Stdout = &output
	cmd.WaitDelay = 250 * time.Millisecond
	err := cmd.Run()
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return bool(output) && err == nil, err
}
