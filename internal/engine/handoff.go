package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/lock"
	"github.com/yxxbc/wmlUpdate/internal/version"
)

// Handoff is a portable inventory, never an authorization to install.
type Handoff struct {
	SchemaVersion    int    `json:"schema_version"`
	AppID            string `json:"app_id"`
	InstalledVersion string `json:"installed_version"`
	Channel          string `json:"channel"`
	OS               string `json:"os"`
	Arch             string `json:"arch"`
}

// ExportHandoff deliberately does not recover, mark or query a release.
func (e *Engine) ExportHandoff(ctx context.Context, installed string) (*Handoff, error) {
	if err := ctx.Err(); err != nil {
		return nil, wrap("cancelled", err)
	}
	v, err := version.Parse(installed)
	if err != nil {
		return nil, wrap("config", err)
	}
	// A handoff should not wait behind an installer and silently transfer a
	// different installation. Reconfirm the host version after a busy result.
	lk, err := lock.Acquire(ctx, e.cfg.StateDir, time.Second)
	if err != nil {
		if ctx.Err() != nil {
			return nil, wrap("cancelled", ctx.Err())
		}
		return nil, wrap("locked", err)
	}
	defer lk.Release()
	st, err := e.Status()
	if err != nil {
		return nil, err
	}
	if st.Pending != nil {
		return nil, fail("state", "unfinished install journal; complete recovery before handoff")
	}
	// A helper waiting for the host to exit does not hold the lock yet.
	plans, err := os.ReadDir(filepath.Join(e.cfg.StateDir, "plans"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, wrap("state", err)
	}
	for _, entry := range plans {
		if strings.EqualFold(filepath.Ext(entry.Name()), ".json") {
			return nil, fail("state", "unresolved deferred install plan; finish it before handoff")
		}
	}
	if st.InstalledVersion != "" {
		old, err := version.Parse(st.InstalledVersion)
		if err != nil {
			return nil, wrap("state", err)
		}
		// Build metadata is part of identity even though it does not affect ordering.
		if old.String() != v.String() {
			return nil, fail("state", "installed version disagrees with updater state; verify the installation before handoff")
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, wrap("cancelled", err)
	}
	return &Handoff{SchemaVersion: 1, AppID: e.cfg.AppID, InstalledVersion: v.String(), Channel: e.cfg.Channel, OS: e.platform.OS, Arch: e.platform.Arch}, nil
}
