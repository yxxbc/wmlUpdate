// Package engine orchestrates checks, verified downloads, installation,
// rollback and the JSON-facing result model.
package engine

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/bufcopy"
	"github.com/yxxbc/wmlUpdate/internal/buildinfo"
	"github.com/yxxbc/wmlUpdate/internal/checksum"
	"github.com/yxxbc/wmlUpdate/internal/config"
	"github.com/yxxbc/wmlUpdate/internal/event"
	"github.com/yxxbc/wmlUpdate/internal/httpx"
	"github.com/yxxbc/wmlUpdate/internal/install"
	"github.com/yxxbc/wmlUpdate/internal/lock"
	"github.com/yxxbc/wmlUpdate/internal/platform"
	"github.com/yxxbc/wmlUpdate/internal/release"
	"github.com/yxxbc/wmlUpdate/internal/source"
	"github.com/yxxbc/wmlUpdate/internal/state"
	"github.com/yxxbc/wmlUpdate/internal/version"
)

// Status values in Result.
const (
	StatusUpdateAvailable = "update_available"
	StatusUpToDate        = "up_to_date"
	StatusUpdated         = "updated"
	StatusDownloaded      = "downloaded"
	StatusApplyScheduled  = "apply_scheduled"
	StatusRolledBack      = "rolled_back"
)

// Error is a typed updater failure with a stable machine-readable code.
type Error struct {
	Code string
	Err  error
}

func (e *Error) Error() string { return e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

// CodeOf returns the stable error code, or "internal".
func CodeOf(err error) string {
	var ue *Error
	if errors.As(err, &ue) {
		return ue.Code
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "cancelled"
	}
	return "internal"
}

func fail(code string, format string, args ...any) error {
	return &Error{Code: code, Err: fmt.Errorf(format, args...)}
}

func wrap(code string, err error) error {
	if err == nil {
		return nil
	}
	return &Error{Code: code, Err: err}
}

// AssetInfo is the public, serializable description of a selected artifact.
type AssetInfo struct {
	Name   string `json:"name"`
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Format string `json:"format,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

// BackendInfo identifies the backend that handled an update.
type BackendInfo struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	ManagerID string `json:"manager_id,omitempty"`
}

// TargetInfo describes the native package target of an adapter update.
type TargetInfo struct {
	TargetID  string `json:"target_id,omitempty"`
	PackageID string `json:"package_id"`
	Version   string `json:"version,omitempty"`
}

// PlanTarget is one target in a validated adapter plan.
type PlanTarget struct {
	TargetID         string `json:"target_id"`
	PackageID        string `json:"package_id"`
	CurrentVersion   string `json:"current_version,omitempty"`
	AvailableVersion string `json:"available_version"`
}

// PlanChange is one change in a validated adapter plan.
type PlanChange struct {
	PackageID  string   `json:"package_id"`
	Action     string   `json:"action"`
	From       string   `json:"from,omitempty"`
	To         string   `json:"to,omitempty"`
	RequiredBy []string `json:"required_by,omitempty"`
	Reason     string   `json:"reason,omitempty"`
}

// PlanInfo is the validated native update plan exposed to hosts.
type PlanInfo struct {
	PlanID            string       `json:"plan_id"`
	ExpiresAt         string       `json:"expires_at"`
	Targets           []PlanTarget `json:"targets"`
	Changes           []PlanChange `json:"changes"`
	DownloadSize      int64        `json:"download_size"`
	RequiresPrivilege bool         `json:"requires_privilege"`
	Warnings          []string     `json:"warnings"`
}

// Result is returned by check, update, fetch, rollback and mark operations.
type Result struct {
	Status          string     `json:"status"`
	CurrentVersion  string     `json:"current_version,omitempty"`
	PreviousVersion string     `json:"previous_version,omitempty"`
	LatestVersion   string     `json:"latest_version,omitempty"`
	Channel         string     `json:"channel,omitempty"`
	Source          string     `json:"source,omitempty"`
	Tag             string     `json:"tag,omitempty"`
	PublishedAt     *time.Time `json:"published_at,omitempty"`
	Notes           string     `json:"notes,omitempty"`
	Mandatory       bool       `json:"mandatory,omitempty"`
	Prerelease      bool       `json:"prerelease,omitempty"`
	Asset           *AssetInfo `json:"asset,omitempty"`
	ArtifactPath    string     `json:"artifact_path,omitempty"`
	PlanID          string     `json:"plan_id,omitempty"`
	HelperPID       int        `json:"helper_pid,omitempty"`

	// Additive fields for package-manager adapter routes.
	Backend     *BackendInfo `json:"backend,omitempty"`
	Target      *TargetInfo  `json:"target,omitempty"`
	Plan        *PlanInfo    `json:"plan,omitempty"`
	OperationID string       `json:"operation_id,omitempty"`
}

// UpdateOptions controls an update.
type UpdateOptions struct {
	CurrentVersion string
	Force          bool
	Defer          bool
	WaitPIDs       []int
}

// FetchOptions controls a fetch.
type FetchOptions struct {
	CurrentVersion string
	Output         string
}

// Engine wires a configuration to sources, state and an event sink.
type Engine struct {
	DetectManager func(context.Context, string) (string, error)
	cfg           *config.Config
	platform      platform.Platform
	sink          event.Sink
	store         *state.Store
	provider      source.Provider
	client        *http.Client
	lockWait      time.Duration
	adapters      *adapterRegistry
	now           func() time.Time
}

// New constructs an engine.
func New(cfg *config.Config, p platform.Platform, sink event.Sink) (*Engine, error) {
	if sink == nil {
		sink = event.NopSink{}
	}
	store, err := state.Open(cfg.StateDir)
	if err != nil {
		return nil, wrap("state", err)
	}
	cacheDir, err := store.Subdir("cache")
	if err != nil {
		cacheDir = ""
	}
	client := httpx.NewClient(cfg.Download.Timeout.Value(), httpx.Policy{
		UserAgent:     buildinfo.UserAgent(),
		AllowInsecure: cfg.Security.AllowInsecureHTTP,
		AllowedHosts:  cfg.Security.AllowedHosts,
		Proxy:         cfg.Download.Proxy,
	})
	provider, err := source.New(cfg, client, cacheDir)
	if err != nil {
		return nil, wrap("config", err)
	}
	adapters, err := newAdapterRegistry(cfg.ManagerAdapters)
	if err != nil {
		client.CloseIdleConnections()
		return nil, wrap("config", err)
	}
	return &Engine{
		cfg:      cfg,
		platform: p,
		sink:     sink,
		store:    store,
		provider: provider,
		client:   client,
		lockWait: 2 * time.Minute,
		adapters: adapters,
		now:      time.Now,
	}, nil
}

// Close releases adapter processes and idle HTTP connections.
func (e *Engine) Close() {
	if e.adapters != nil {
		e.adapters.Close()
	}
	e.client.CloseIdleConnections()
}

// Check is an internal release candidate with the resolved asset. It is
// exported only inside the module so the public SDK can apply a checked release
// without re-fetching mutable source metadata.
type Check struct {
	Result  *Result
	Current version.Version
	Release *release.Release
	Asset   release.Asset
	Mirrors []release.Asset

	adapter *adapterSnapshot
}

// Check reports whether a newer release exists without downloading it.
func (e *Engine) Check(ctx context.Context, currentVersion string) (*Result, error) {
	chk, err := e.CheckDetailed(ctx, currentVersion)
	if err != nil {
		return nil, err
	}
	return chk.Result, nil
}

// CheckDetailed resolves the current version, fetches the latest release and
// selects a platform asset.
func (e *Engine) CheckDetailed(ctx context.Context, currentVersion string) (*Check, error) {
	r, err := e.selectRoute(ctx, false)
	if err != nil {
		return nil, err
	}
	st, err := e.store.Load(e.cfg.AppID)
	if err != nil {
		return nil, wrap("state", err)
	}
	current, err := e.resolveCurrent(currentVersion, st)
	if err != nil {
		return nil, err
	}
	if r.kind == backendAdapter {
		return e.checkAdapter(ctx, r.adapterRoute, current)
	}
	return e.checkWith(ctx, current)
}

func (e *Engine) checkWith(ctx context.Context, current version.Version) (*Check, error) {
	e.emitLog("source", "querying %s source", e.provider.Name())
	var rel *release.Release
	var asset release.Asset
	var mirrors []release.Asset
	if provider, ok := e.provider.(source.CandidateProvider); ok {
		var err error
		rel, asset, mirrors, err = e.pickNewest(ctx, current, provider)
		if err != nil {
			return nil, err
		}
	} else {
		var err error
		rel, err = e.provider.Fetch(ctx)
		if err != nil {
			if errors.Is(err, source.ErrNoRelease) {
				return nil, wrap("no_release", err)
			}
			return nil, wrap("source", err)
		}
		asset, err = e.checkedAsset(rel)
		if err != nil {
			return nil, err
		}
	}
	res := &Result{
		CurrentVersion: current.String(),
		LatestVersion:  rel.Version.String(),
		Channel:        rel.Channel,
		Source:         rel.Source,
		Tag:            rel.Tag,
		Notes:          truncate(rel.Notes, 256<<10),
		Mandatory:      rel.Mandatory,
		Prerelease:     rel.Prerelease,
		Asset: &AssetInfo{
			Name:   asset.Name,
			OS:     asset.OS,
			Arch:   asset.Arch,
			Format: asset.Format,
			SHA256: strings.ToLower(asset.SHA256),
			Size:   asset.Size,
		},
	}
	if !rel.PublishedAt.IsZero() {
		t := rel.PublishedAt.UTC()
		res.PublishedAt = &t
	}
	if rel.Version.Compare(current) > 0 {
		res.Status = StatusUpdateAvailable
	} else {
		res.Status = StatusUpToDate
	}
	return &Check{Result: res, Current: current, Release: rel, Asset: asset, Mirrors: mirrors}, nil
}

// pickNewest ranks only eligible candidates and never interprets partial
// discovery as proof that no update exists.
func (e *Engine) pickNewest(ctx context.Context, current version.Version, provider source.CandidateProvider) (*release.Release, release.Asset, []release.Asset, error) {
	candidates, err := provider.FetchCandidates(ctx)
	if err != nil {
		return nil, release.Asset{}, nil, wrap("cancelled", err)
	}
	var best *release.Release
	var asset release.Asset
	var failures []error
	type eligible struct {
		release *release.Release
		asset   release.Asset
	}
	var checked []eligible
	for i, candidate := range candidates {
		if candidate.Err != nil {
			if !errors.Is(candidate.Err, source.ErrNoRelease) {
				failures = append(failures, candidate.Err)
			}
			continue
		}
		rel := candidate.Release
		selected, err := e.checkedNewestAsset(rel)
		if err != nil {
			failures = append(failures, fmt.Errorf("source %d: %w", i+1, err))
			continue
		}
		checked = append(checked, eligible{rel, selected})
		if best == nil || rel.Version.Compare(best.Version) > 0 {
			best, asset = rel, selected
		}
	}
	if len(failures) > 0 && (best == nil || best.Version.Compare(current) <= 0) {
		return nil, release.Asset{}, nil, wrap("source_incomplete", fmt.Errorf("could not determine whether a newer release exists: %w", errors.Join(failures...)))
	}
	if best == nil {
		return nil, release.Asset{}, nil, wrap("no_release", source.ErrNoRelease)
	}
	var mirrors []release.Asset
	for _, c := range checked {
		if c.release != best && c.release.Version.String() == best.Version.String() && sameArtifact(asset, c.asset) {
			mirrors = append(mirrors, c.asset)
		}
	}
	return best, asset, mirrors, nil
}

// checkedNewestAsset excludes explicitly incompatible metadata before any
// filename rule can infer a platform, and rejects artifacts with no permitted
// URL before they can outrank a usable release from another source.
func (e *Engine) checkedNewestAsset(rel *release.Release) (release.Asset, error) {
	filtered := *rel
	filtered.Assets = make([]release.Asset, 0, len(rel.Assets))
	for _, asset := range rel.Assets {
		if asset.OS != "" && !strings.EqualFold(asset.OS, e.platform.OS) {
			continue
		}
		if strings.EqualFold(asset.Arch, "universal") && e.platform.OS == "darwin" &&
			(e.platform.Arch == "amd64" || e.platform.Arch == "arm64") {
			// Treat Darwin universal manifests as architecture-neutral. The
			// selected asset still gets the actual client architecture.
			asset.Arch = ""
		}
		if asset.Arch != "" && !strings.EqualFold(asset.Arch, e.platform.Arch) {
			continue
		}
		filtered.Assets = append(filtered.Assets, asset)
	}
	asset, err := e.checkedAsset(&filtered)
	if err != nil {
		return release.Asset{}, err
	}
	if asset.Size < 0 || asset.Size > e.cfg.Download.MaxBytes {
		return release.Asset{}, fail("no_asset", "artifact %s is outside the configured download size limit", asset.Name)
	}
	policy := httpx.Policy{AllowInsecure: e.cfg.Security.AllowInsecureHTTP, AllowedHosts: e.cfg.Security.AllowedHosts}
	for _, raw := range append([]string{asset.URL}, asset.FallbackURLs...) {
		u, err := url.Parse(raw)
		if err == nil && u.Host != "" && httpx.CheckURL(u, policy) == nil {
			return asset, nil
		}
	}
	return release.Asset{}, fail("no_asset", "artifact %s has no URL allowed by the network policy", asset.Name)
}

func (e *Engine) checkedAsset(rel *release.Release) (release.Asset, error) {
	asset, err := selectAsset(rel, e.cfg, e.platform)
	if err != nil {
		return release.Asset{}, wrap("no_asset", err)
	}
	if asset.SHA256 == "" && !e.cfg.Security.AllowUnverifiedAssets {
		return release.Asset{}, fail("integrity", "release %s has no SHA-256 for %s and security.allow_unverified_assets is false", rel.Tag, asset.Name)
	}
	if asset.SHA256 != "" && !validSHA256(asset.SHA256) {
		return release.Asset{}, fail("integrity", "release %s has an invalid SHA-256 for %s", rel.Tag, asset.Name)
	}
	if err := e.validateAsset(asset); err != nil {
		return release.Asset{}, err
	}
	return asset, nil
}

// Update checks, downloads, verifies and installs the latest release.
func (e *Engine) Update(ctx context.Context, opts UpdateOptions) (*Result, error) {
	r, err := e.selectRoute(ctx, true)
	if err != nil {
		return nil, err
	}
	if r.kind == backendAdapter {
		return e.updateAdapter(ctx, r.adapterRoute, opts)
	}
	if opts.Defer && e.cfg.Install.Type == "external" {
		return nil, fail("config", "--defer cannot be used with install.type external")
	}
	lk, err := e.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer lk.Release()

	st, mgr, err := e.loadForWrite()
	if err != nil {
		return nil, err
	}
	if err := e.recover(mgr); err != nil {
		return nil, err
	}
	current, err := e.resolveCurrent(opts.CurrentVersion, st)
	if err != nil {
		return nil, err
	}
	chk, err := e.checkWith(ctx, current)
	if err != nil {
		return nil, err
	}
	if opts.Force {
		chk.Result.Status = StatusUpdateAvailable
	}
	if chk.Result.Status == StatusUpToDate {
		e.recordCheck(st)
		_ = e.store.Save(st)
		return chk.Result, nil
	}
	return e.installChecked(ctx, st, mgr, chk, opts)
}

// ApplyChecked installs a release previously returned by CheckDetailed. It does
// not re-fetch metadata: the source release and selected asset are retained in
// the Check value and the artifact is still downloaded and verified.
func (e *Engine) ApplyChecked(ctx context.Context, chk *Check, opts UpdateOptions) (*Result, error) {
	r, err := e.selectRoute(ctx, true)
	if err != nil {
		return nil, err
	}
	if chk == nil || chk.Result == nil {
		return nil, fail("no_update", "no checked update was supplied")
	}
	if chk.Result.Status != StatusUpdateAvailable {
		return nil, fail("no_update", "release %s is not newer than the current version", chk.Result.LatestVersion)
	}
	if chk.adapter != nil {
		if r.kind != backendAdapter {
			return nil, adapterConflictFailure(chk.adapter.adapterID, "backend changed between check and apply")
		}
		if opts.Defer || len(opts.WaitPIDs) > 0 {
			return nil, adapterUnsupportedFailure(chk.adapter.adapterID, "deferred apply is not supported by package manager adapters")
		}
		lk, err := e.acquire(ctx)
		if err != nil {
			return nil, err
		}
		defer lk.Release()
		st, mgr, err := e.loadForWrite()
		if err != nil {
			return nil, err
		}
		if err := e.recover(mgr); err != nil {
			return nil, err
		}
		return e.applyAdapterLocked(ctx, r.adapterRoute, chk, st)
	}
	if chk.Release == nil {
		return nil, fail("no_update", "no checked update was supplied")
	}
	if r.kind == backendAdapter {
		return nil, adapterConflictFailure(r.entry.cfg.ID, "backend changed between check and apply")
	}
	if opts.Defer && e.cfg.Install.Type == "external" {
		return nil, fail("config", "--defer cannot be used with install.type external")
	}
	lk, err := e.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer lk.Release()
	st, mgr, err := e.loadForWrite()
	if err != nil {
		return nil, err
	}
	if err := e.recover(mgr); err != nil {
		return nil, err
	}
	// A concurrent Apply may have installed the checked release while this
	// call waited for the lock. The installation state is authoritative here:
	// do not write the same release twice or report a stale previous version.
	if st.InstalledVersion != "" {
		if installed, parseErr := version.Parse(st.InstalledVersion); parseErr == nil &&
			installed.Compare(chk.Release.Version) >= 0 {
			res := cloneResult(chk.Result)
			res.Status = StatusUpToDate
			res.CurrentVersion = installed.String()
			e.recordCheck(st)
			_ = e.store.Save(st)
			return res, nil
		}
	}
	return e.installChecked(ctx, st, mgr, chk, opts)
}

func (e *Engine) installChecked(ctx context.Context, st *state.State, mgr *install.Manager, chk *Check, opts UpdateOptions) (*Result, error) {
	if opts.Defer && e.cfg.Install.Type == "external" {
		return nil, fail("config", "--defer cannot be used with install.type external")
	}
	current := chk.Current
	rel := chk.Release
	asset := chk.Asset
	res := cloneResult(chk.Result)

	artifactPath, artifactDigest, err := e.download(ctx, chk)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, wrap("cancelled", err)
	}
	res.ArtifactPath = artifactPath
	if res.Asset.SHA256 == "" {
		res.Asset.SHA256 = artifactDigest
	}
	if e.cfg.Install.Type == "external" {
		st.LastCheck = time.Now().UTC()
		st.Channel = e.cfg.Channel
		_ = e.store.Save(st)
		res.Status = StatusDownloaded
		res.CurrentVersion = current.String()
		return res, nil
	}

	plan, err := install.Prepare(ctx, e.cfg, e.platform, asset, artifactPath, rel.Version.String(), current.String(), e.sink)
	if err != nil && ctx.Err() != nil {
		return nil, wrap("cancelled", ctx.Err())
	}
	if err != nil {
		return nil, wrap("install", err)
	}
	if err := ctx.Err(); err != nil {
		cleanupPlan(plan)
		return nil, wrap("cancelled", err)
	}
	if opts.Defer {
		pid, err := e.schedule(ctx, plan, opts.WaitPIDs)
		if err != nil {
			cleanupPlan(plan)
			return nil, wrap("install", err)
		}
		st.LastCheck = time.Now().UTC()
		st.Channel = e.cfg.Channel
		_ = e.store.Save(st)
		res.Status = StatusApplyScheduled
		res.PlanID = plan.ID
		res.HelperPID = pid
		return res, nil
	}

	st.LastCheck = time.Now().UTC()
	st.Channel = e.cfg.Channel
	if err := mgr.Apply(ctx, plan); err != nil {
		cleanupPlan(plan)
		return nil, wrap("install", err)
	}
	res.Status = StatusUpdated
	res.PreviousVersion = current.String()
	res.CurrentVersion = rel.Version.String()
	return res, nil
}

// Fetch downloads and verifies an artifact without installing it.
func (e *Engine) Fetch(ctx context.Context, opts FetchOptions) (*Result, error) {
	r, err := e.selectRoute(ctx, false)
	if err != nil {
		return nil, err
	}
	if r.kind == backendAdapter {
		return nil, adapterUnsupportedFailure(r.entry.cfg.ID, "fetch is not supported for package manager adapters")
	}
	lk, err := e.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer lk.Release()
	st, err := e.store.Load(e.cfg.AppID)
	if err != nil {
		return nil, wrap("state", err)
	}
	current, err := e.resolveCurrent(opts.CurrentVersion, st)
	if err != nil {
		return nil, err
	}
	chk, err := e.checkWith(ctx, current)
	if err != nil {
		return nil, err
	}
	res := chk.Result
	if res.Status == StatusUpToDate {
		return res, nil
	}
	artifactPath, artifactDigest, err := e.download(ctx, chk)
	if err != nil {
		return nil, err
	}
	if res.Asset.SHA256 == "" {
		res.Asset.SHA256 = artifactDigest
	}
	if opts.Output != "" {
		absOutput, err := filepath.Abs(opts.Output)
		if err != nil {
			return nil, wrap("io", err)
		}
		if err := copyOutput(artifactPath, absOutput); err != nil {
			return nil, wrap("io", err)
		}
		res.ArtifactPath = absOutput
	} else {
		res.ArtifactPath = artifactPath
	}
	res.Status = StatusDownloaded
	e.recordCheck(st)
	_ = e.store.Save(st)
	return res, nil
}

// Rollback restores the latest retained backup.
func (e *Engine) Rollback(ctx context.Context) (*Result, error) {
	r, err := e.selectRoute(ctx, true)
	if err != nil {
		return nil, err
	}
	if r.kind == backendAdapter {
		return e.rollbackAdapter(ctx, r.adapterRoute)
	}
	lk, err := e.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer lk.Release()
	st, mgr, err := e.loadForWrite()
	if err != nil {
		return nil, err
	}
	if err := e.recover(mgr); err != nil {
		return nil, err
	}
	previous := st.InstalledVersion
	backup, err := mgr.Rollback(ctx)
	if err != nil {
		return nil, wrap("rollback", err)
	}
	return &Result{
		Status:          StatusRolledBack,
		PreviousVersion: previous,
		CurrentVersion:  backup.Version,
		Channel:         e.cfg.Channel,
	}, nil
}

// MarkInstalled records a version installed outside the built-in installer.
func (e *Engine) MarkInstalled(ctx context.Context, versionString, digest string) (*Result, error) {
	r, err := e.selectRoute(ctx, true)
	if err != nil {
		return nil, err
	}
	if r.kind == backendAdapter {
		return nil, adapterUnsupportedFailure(r.entry.cfg.ID, "mark is not supported for package manager adapters")
	}
	lk, err := e.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer lk.Release()
	v, err := version.Parse(strings.TrimSpace(versionString))
	if err != nil {
		return nil, wrap("config", err)
	}
	digest = strings.ToLower(strings.TrimSpace(digest))
	if digest != "" && !validSHA256(digest) {
		return nil, fail("config", "sha256 must be 64 hexadecimal characters")
	}
	_, mgr, err := e.loadForWrite()
	if err != nil {
		return nil, err
	}
	if err := e.recover(mgr); err != nil {
		return nil, err
	}
	st, err := e.store.Load(e.cfg.AppID)
	if err != nil {
		return nil, wrap("state", err)
	}
	previous := st.InstalledVersion
	st.InstalledVersion = v.String()
	st.Channel = e.cfg.Channel
	st.LastUpdate = &state.Record{
		Version:         v.String(),
		PreviousVersion: previous,
		InstalledAt:     time.Now().UTC(),
		Strategy:        "external",
		SHA256:          strings.ToLower(strings.TrimSpace(digest)),
	}
	if err := e.store.Save(st); err != nil {
		return nil, wrap("state", err)
	}
	return &Result{
		Status:          "marked",
		PreviousVersion: previous,
		CurrentVersion:  v.String(),
		Channel:         e.cfg.Channel,
	}, nil
}

// Status returns persisted updater state for diagnostics.
func (e *Engine) Status() (*state.State, error) {
	st, err := e.store.Load(e.cfg.AppID)
	if err != nil {
		return nil, wrap("state", err)
	}
	return st, nil
}

func (e *Engine) acquire(ctx context.Context) (*lock.Lock, error) {
	lk, err := lock.Acquire(ctx, e.cfg.StateDir, e.lockWait)
	if err != nil {
		// Waiting for the lock respects the caller's context; report that as a
		// cancellation rather than a busy lock so callers do not retry it.
		if ctx.Err() != nil {
			return nil, wrap("cancelled", ctx.Err())
		}
		return nil, wrap("locked", err)
	}
	return lk, nil
}

func (e *Engine) loadForWrite() (*state.State, *install.Manager, error) {
	st, err := e.store.Load(e.cfg.AppID)
	if err != nil {
		return nil, nil, wrap("state", err)
	}
	return st, &install.Manager{
		Store:       e.store,
		Data:        st,
		KeepBackups: e.cfg.Install.KeepBackups,
		Sink:        e.sink,
	}, nil
}

func (e *Engine) recover(mgr *install.Manager) error {
	warnings, err := mgr.Recover()
	for _, w := range warnings {
		e.sink.Emit(event.Event{Type: event.TypeWarning, Phase: "recover", Message: w})
	}
	if err != nil {
		return wrap("state", err)
	}
	return nil
}

func (e *Engine) resolveCurrent(explicit string, st *state.State) (version.Version, error) {
	candidates := []string{explicit, st.InstalledVersion, e.cfg.CurrentVersion}
	var raw string
	for _, c := range candidates {
		if strings.TrimSpace(c) != "" {
			raw = c
			break
		}
	}
	if raw == "" {
		return version.Version{}, fail("config", "current version is unknown; pass --current-version or set current_version")
	}
	v, err := version.Parse(raw)
	if err != nil {
		return version.Version{}, wrap("config", err)
	}
	return v, nil
}

func sameArtifact(a, b release.Asset) bool {
	return validSHA256(a.SHA256) && strings.EqualFold(a.SHA256, b.SHA256) &&
		(a.Size == 0 || b.Size == 0 || a.Size == b.Size)
}

func (e *Engine) download(ctx context.Context, chk *Check) (string, string, error) {
	rel, asset := chk.Release, chk.Asset
	if asset.SHA256 != "" && !validSHA256(asset.SHA256) {
		return "", "", fail("integrity", "invalid SHA-256 for %s", asset.Name)
	}
	downloads, err := e.store.Subdir("downloads")
	if err != nil {
		return "", "", wrap("state", err)
	}
	base := sanitizeFilename(path.Base(asset.Name))
	if base == "" {
		base = "artifact"
	}
	key := rel.Version.String() + "__" + base
	if asset.SHA256 != "" {
		key = strings.ToLower(asset.SHA256) + "__" + base
	}
	dest := filepath.Join(downloads, key)

	if asset.SHA256 != "" {
		if info, err := os.Lstat(dest); err == nil {
			if err := ctx.Err(); err != nil {
				return "", "", wrap("cancelled", err)
			}
			// Reject impossible sizes before reading the entire cache entry.
			if info.Mode().IsRegular() && (asset.Size <= 0 || info.Size() == asset.Size) && info.Size() <= e.cfg.Download.MaxBytes {
				digest, _, err := checksum.FileContext(ctx, dest)
				if ctx.Err() != nil {
					return "", "", wrap("cancelled", ctx.Err())
				}
				if err == nil && strings.EqualFold(digest, asset.SHA256) {
					e.emitLog("download", "using cached verified artifact")
					return dest, strings.ToLower(asset.SHA256), nil
				}
			}
			_ = os.Remove(dest)
		}
	} else {
		// Unverified artifacts are never reused: there is no digest with which
		// to decide whether an existing file is the intended download.
		_ = os.Remove(dest)
	}

	verified := asset.SHA256 != ""
	if e.cfg.Download.EnableDelta && verified && rel.DeltaIndexURL != "" && asset.Size > 0 && asset.Size <= e.cfg.Download.MaxBytes {
		if err := e.tryDelta(ctx, chk, downloads, dest); err == nil {
			return dest, strings.ToLower(asset.SHA256), nil
		}
		if err := ctx.Err(); err != nil {
			return "", "", wrap("cancelled", err)
		}
		e.emitLog("download", "delta unavailable; using the full artifact")
	}
	// Bound the artifact cache only when a new download is about to start; a
	// cache hit returned above and must not be pruned.
	pruneDownloads(ctx, downloads)
	if err := ctx.Err(); err != nil {
		return "", "", wrap("cancelled", err)
	}
	if !verified {
		e.sink.Emit(event.Event{
			Type:    event.TypeWarning,
			Phase:   "download",
			Message: "artifact has no SHA-256; security.allow_unverified_assets is enabled",
		})
	}
	e.emitProgress("download", 0, asset.Size)

	seen := make(map[string]bool)
	var lastErr error
	var downloaded int64
	tryAsset := func(a release.Asset) bool {
		urls := append([]string{a.URL}, a.FallbackURLs...)
		primaryHost := hostOfURL(a.URL)
		for _, rawURL := range urls {
			if rawURL == "" || seen[rawURL] {
				continue
			}
			seen[rawURL] = true
			headers := a.Headers
			if hostOfURL(rawURL) != primaryHost {
				// Never forward a source token to a mirror on another host.
				headers = nil
			}
			if !verified {
				_ = os.Remove(dest + ".part")
			}
			n, err := httpx.Download(ctx, e.client, httpx.DownloadOptions{
				URL:             rawURL,
				Headers:         headers,
				Dest:            dest,
				ExpectedSHA256:  a.SHA256,
				ExpectedSize:    a.Size,
				MaxBytes:        e.cfg.Download.MaxBytes,
				Retries:         e.cfg.Download.Retries,
				Concurrency:     e.cfg.Download.Concurrency,
				StallTimeout:    e.cfg.Download.StallTimeout.Value(),
				AllowUnverified: !verified,
				Progress: func(current, total int64) {
					e.emitProgress("download", current, total)
				},
			})
			if err == nil {
				downloaded = n
				return true
			}
			lastErr = err
			if !verified {
				_ = os.Remove(dest + ".part")
			}
			if ctx.Err() != nil || errors.Is(err, syscall.ENOSPC) {
				return false
			}
			e.sink.Emit(event.Event{
				Type:    event.TypeWarning,
				Phase:   "download",
				Message: "download attempt failed; trying the next mirror",
			})
		}
		return false
	}

	finish := func() (string, string, error) {
		path, digest, err := e.finishDownload(ctx, dest, downloaded, verified)
		if digest == "" {
			digest = strings.ToLower(asset.SHA256)
		}
		return path, digest, err
	}
	if tryAsset(asset) {
		return finish()
	}
	for _, mirror := range chk.Mirrors {
		if ctx.Err() != nil || errors.Is(lastErr, syscall.ENOSPC) {
			break
		}
		if tryAsset(mirror) {
			return finish()
		}
	}
	if err := ctx.Err(); err != nil {
		return "", "", wrap("cancelled", err)
	}

	if errors.Is(lastErr, syscall.ENOSPC) {
		return "", "", wrap("io", lastErr)
	}
	// A source chain can provide the same version from another mirror after
	// metadata succeeded but the artifact host is unreachable. The fallback
	// must have the same SHA-256 as the checked release.
	if fp, ok := e.provider.(source.FallbackProvider); ok && verified {
		e.emitLog("download", "primary artifact failed; checking fallback sources")
		fallbacks, fallbackErr := fp.FallbackReleases(ctx, rel.Version)
		for _, fallbackRelease := range fallbacks {
			if errors.Is(lastErr, syscall.ENOSPC) {
				break
			}
			fallbackAsset, err := selectAsset(fallbackRelease, e.cfg, e.platform)
			if err != nil || fallbackRelease.Version.String() != rel.Version.String() || !sameArtifact(asset, fallbackAsset) {
				continue
			}
			if tryAsset(fallbackAsset) {
				return finish()
			}
		}
		if fallbackErr != nil && lastErr == nil {
			lastErr = fallbackErr
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no download URL succeeded")
	}
	code := "network"
	var se *httpx.StatusError
	switch {
	case errors.Is(lastErr, httpx.ErrChecksum), errors.Is(lastErr, io.ErrUnexpectedEOF):
		code = "integrity"
	case errors.As(lastErr, &se):
		code = "network"
	case isIOError(lastErr):
		code = "io"
	}
	return "", "", wrap(code, lastErr)
}

// isIOError reports whether a download failure came from local filesystem I/O
// (permissions, missing paths, rename/sync errors, disk space) rather than the
// network protocol.
func isIOError(err error) bool {
	if errors.Is(err, syscall.ENOSPC) {
		return true
	}
	var pathErr *os.PathError
	var linkErr *os.LinkError
	var sysErr *os.SyscallError
	return errors.As(err, &pathErr) || errors.As(err, &linkErr) || errors.As(err, &sysErr)
}

// finishDownload finalizes a downloaded artifact. For unverified artifacts it
// returns the computed digest so callers do not have to hash the file again.
func (e *Engine) finishDownload(ctx context.Context, dest string, n int64, verified bool) (string, string, error) {
	if !verified {
		digest, size, err := checksum.FileContext(ctx, dest)
		if ctx.Err() != nil {
			return "", "", wrap("cancelled", ctx.Err())
		}
		if err != nil {
			return "", "", wrap("integrity", err)
		}
		e.sink.Emit(event.Event{
			Type:    event.TypeWarning,
			Phase:   "verify",
			Message: fmt.Sprintf("unverified artifact downloaded: sha256=%s size=%d", digest, size),
		})
		return dest, digest, nil
	}
	e.emitLog("verify", "SHA-256 verified (%d bytes)", n)
	return dest, "", nil
}

func hostOfURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

const (
	// Keep recent artifacts as delta bases and to make a repeated fetch cheap,
	// but stop the download cache from growing without bound.
	keepDownloadArtifacts = 4
	downloadGrace         = 24 * time.Hour
	partialRetention      = 7 * 24 * time.Hour
)

// pruneDownloads bounds the artifact cache. The newest few artifacts are kept
// for delta bases; older ones and stale partial downloads are removed. A fresh
// .part file is preserved so an interrupted download can still resume.
func pruneDownloads(ctx context.Context, dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	defer d.Close()
	type artifact struct {
		name string
		mod  time.Time
	}
	// A candidate displaced from the newest four can never re-enter them,
	// so a directory with thousands of files still needs just one small batch.
	var newest [keepDownloadArtifacts]artifact
	now := time.Now()
	for ctx.Err() == nil {
		entries, readErr := d.ReadDir(128)
		for _, entry := range entries {
			if ctx.Err() != nil {
				return
			}
			if entry.IsDir() {
				continue
			}
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			item := artifact{entry.Name(), info.ModTime()}
			if strings.HasSuffix(item.name, ".part") {
				if now.Sub(item.mod) > partialRetention {
					_ = os.Remove(filepath.Join(dir, item.name))
				}
				continue
			}
			for i, kept := range newest {
				if kept.name == "" || item.mod.After(kept.mod) || (item.mod.Equal(kept.mod) && item.name < kept.name) {
					newest[i], item = item, kept
					if item.name == "" {
						break
					}
				}
			}
			if item.name != "" && now.Sub(item.mod) > downloadGrace {
				_ = os.Remove(filepath.Join(dir, item.name))
			}
		}
		if readErr != nil {
			return
		}
	}
}

func (e *Engine) recordCheck(st *state.State) {
	st.LastCheck = time.Now().UTC()
	st.Channel = e.cfg.Channel
}

func (e *Engine) emitLog(phase, format string, args ...any) {
	e.sink.Emit(event.Event{Type: event.TypeLog, Phase: phase, Message: fmt.Sprintf(format, args...)})
}

func (e *Engine) emitProgress(phase string, current, total int64) {
	pct := float64(0)
	if total > 0 {
		pct = float64(current) / float64(total) * 100
		if pct > 100 {
			pct = 100
		}
	}
	e.sink.Emit(event.Event{Type: event.TypeProgress, Phase: phase, Bytes: current, Total: total, Percent: pct})
}

func (e *Engine) validateAsset(asset release.Asset) error {
	if e.cfg.Install.Type != "directory" {
		return nil
	}
	switch asset.Format {
	case "zip", "tar.gz", "tar":
		return nil
	default:
		return fail("no_asset", "directory installs require a zip, tar.gz or tar artifact; asset %s has format %q", asset.Name, asset.Format)
	}
}

func cloneResult(r *Result) *Result {
	if r == nil {
		return nil
	}
	c := *r
	if r.Asset != nil {
		a := *r.Asset
		c.Asset = &a
	}
	if r.PublishedAt != nil {
		t := *r.PublishedAt
		c.PublishedAt = &t
	}
	if r.Backend != nil {
		b := *r.Backend
		c.Backend = &b
	}
	if r.Target != nil {
		t := *r.Target
		c.Target = &t
	}
	if r.Plan != nil {
		p := *r.Plan
		p.Targets = append([]PlanTarget(nil), r.Plan.Targets...)
		p.Warnings = append([]string(nil), r.Plan.Warnings...)
		p.Changes = make([]PlanChange, 0, len(r.Plan.Changes))
		for _, ch := range r.Plan.Changes {
			ch.RequiredBy = append([]string(nil), ch.RequiredBy...)
			p.Changes = append(p.Changes, ch)
		}
		c.Plan = &p
	}
	return &c
}

func validSHA256(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "\n\n[truncated]"
}

func sanitizeFilename(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) > 100 {
		ext := filepath.Ext(out)
		out = out[:100-len(ext)] + ext
	}
	return strings.Trim(out, ".")
}

func copyOutput(src, dst string) error {
	if dst == "" {
		return errors.New("output path is empty")
	}
	abs, err := filepath.Abs(dst)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(abs), ".wml-fetch-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := bufcopy.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o755); err != nil {
		return err
	}
	return os.Rename(tmpName, abs)
}

func cleanupPlan(plan *install.Plan) {
	if plan == nil {
		return
	}
	if plan.Stage != "" {
		_ = os.RemoveAll(plan.Stage)
	}
	// Never delete plan.Backup here: a failed apply may need it for recovery.
	_ = os.Remove(install.PlanPath(plan.StateDir, plan.ID))
}
