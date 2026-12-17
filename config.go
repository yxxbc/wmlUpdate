package wmlupdate

import (
	"errors"
	"fmt"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/config"
	"github.com/yxxbc/wmlUpdate/internal/platform"
)

// Config is the programmatic form of the updater configuration. It mirrors the
// updater.json schema but is intentionally limited to the fields an embedding
// application needs. Use Options.ConfigPath when you want to ship a JSON file
// with environment expansion and schema support.
type Config struct {
	AppID          string         `json:"app_id"`
	Channel        string         `json:"channel,omitempty"`
	CurrentVersion string         `json:"current_version,omitempty"`
	Source         SourceConfig   `json:"source"`
	AssetRules     []AssetRule    `json:"asset_rules,omitempty"`
	Install        InstallConfig  `json:"install"`
	StateDir       string         `json:"state_dir,omitempty"`
	Security       SecurityConfig `json:"security,omitempty"`
	Download       DownloadConfig `json:"download,omitempty"`
	// ManagerAdapters configures optional external package-manager adapters.
	ManagerAdapters []ManagerAdapterConfig `json:"manager_adapters,omitempty"`
}

// ManagerAdapterConfig describes one external package-manager adapter.
// It mirrors manager_adapters[] in updater.json (WUAP v1).
type ManagerAdapterConfig struct {
	ID        string            `json:"id"`
	Enabled   bool              `json:"enabled,omitempty"`
	Transport string            `json:"transport,omitempty"`
	Command   string            `json:"command"`
	Args      []string          `json:"args,omitempty"`
	Timeout   time.Duration     `json:"timeout,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
}

// Source type values.
const (
	SourceGitHub  = "github"
	SourceStatic  = "static"
	SourceChain   = "chain"
	SourceNewest  = "newest"
	SourceMirrors = "mirrors"
)

// SourceConfig describes GitHub Releases or a self-hosted manifest.
type SourceConfig struct {
	Type string `json:"type"`

	// Chain tries sources in order. Newest checks sources concurrently. Mirrors
	// adaptively orders healthy leaf sources and cools down failing ones.
	Sources []SourceConfig `json:"sources,omitempty"`

	// Health controls adaptive mirror scoring. It is only valid for mirrors.
	Health MirrorHealthConfig `json:"health,omitempty"`

	// GitHub Releases.
	Owner             string `json:"owner,omitempty"`
	Repo              string `json:"repo,omitempty"`
	APIBase           string `json:"api_base,omitempty"`
	TagPrefix         string `json:"tag_prefix,omitempty"`
	TokenEnv          string `json:"token_env,omitempty"`
	IncludePrerelease bool   `json:"include_prerelease,omitempty"`

	PrereleaseFilter *PrereleaseFilter `json:"prerelease_filter,omitempty"`
	// Self-hosted static manifest.
	ManifestURL  string            `json:"manifest_url,omitempty"`
	ManifestURLs []string          `json:"manifest_urls,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`

	// AssetMirrors are URL templates for download failover.
	AssetMirrors []string `json:"asset_mirrors,omitempty"`
}

// MirrorHealthConfig controls failure isolation and recovery for mirrors.
type MirrorHealthConfig struct {
	FailureThreshold int           `json:"failure_threshold,omitempty"`
	Cooldown         time.Duration `json:"cooldown,omitempty"`
}

// PrereleaseFilter narrows GitHub results after the channel opt-in check.
type PrereleaseFilter struct {
	// Identifiers match the first dot-separated SemVer prerelease identifier exactly.
	Identifiers []string `json:"identifiers"`
	// Only restricts results to matching prereleases; final releases are excluded.
	Only bool `json:"only,omitempty"`
}

// AssetRule selects a release asset for a platform. Rules are evaluated in
// order. Match supports {version}, {tag}, {os}, {arch} and glob wildcards.
type AssetRule struct {
	OS     string `json:"os,omitempty"`
	Arch   string `json:"arch,omitempty"`
	Match  string `json:"match,omitempty"`
	Format string `json:"format,omitempty"`
}

// Install type values.
const (
	InstallDirectory = "directory"
	InstallFile      = "file"
	InstallCommand   = "command"
	InstallExternal  = "external"
)

// InstallConfig controls how a verified artifact is applied.
type InstallConfig struct {
	// UpdatePolicy defaults to self. Manager names the owner in managed mode.
	UpdatePolicy    string            `json:"update_policy,omitempty"`
	Manager         string            `json:"manager,omitempty"`
	Type            string            `json:"type"`
	Path            string            `json:"path,omitempty"`
	Paths           map[string]string `json:"paths,omitempty"`
	StripComponents int               `json:"strip_components,omitempty"`
	Preserve        []string          `json:"preserve,omitempty"`
	FileMode        string            `json:"file_mode,omitempty"`
	KeepBackups     int               `json:"keep_backups,omitempty"`

	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	WorkDir string            `json:"workdir,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Timeout time.Duration     `json:"timeout,omitempty"`

	RelaunchPath string   `json:"relaunch_path,omitempty"`
	RelaunchArgs []string `json:"relaunch_args,omitempty"`

	MacOS MacOSConfig `json:"macos,omitempty"`
}

// MacOSConfig controls optional post-install metadata handling on macOS.
type MacOSConfig struct {
	// RemoveQuarantine removes com.apple.quarantine recursively. This bypasses
	// Gatekeeper's first-launch check; enable only for verified updates.
	RemoveQuarantine bool `json:"remove_quarantine,omitempty"`
	// AdHocSign force-signs the target with an ad-hoc signature. This can make
	// unsigned bundles launch, but destroys Developer ID signatures and
	// notarization; use only for unsigned distributions.
	AdHocSign bool `json:"ad_hoc_sign,omitempty"`
	// AllowSignerChange permits a Developer ID team change. By default an
	// installed signed .app requires the downloaded app to have the same team.
	AllowSignerChange bool `json:"allow_signer_change,omitempty"`
}

// SecurityConfig controls signature verification and network boundaries.
type SecurityConfig struct {
	PublicKey               string   `json:"public_key,omitempty"`
	PublicKeyFile           string   `json:"public_key_file,omitempty"`
	ChecksumsAsset          string   `json:"checksums_asset,omitempty"`
	ChecksumsSignatureAsset string   `json:"checksums_signature_asset,omitempty"`
	AllowedHosts            []string `json:"allowed_hosts,omitempty"`
	AllowInsecureHTTP       bool     `json:"allow_insecure_http,omitempty"`
	AllowUnverifiedAssets   bool     `json:"allow_unverified_assets,omitempty"`
}

// DownloadConfig bounds downloads and retries.
type DownloadConfig struct {
	// EnableDelta opts into signed binary deltas when the exact base is available.
	EnableDelta bool          `json:"enable_delta,omitempty"`
	MaxBytes    int64         `json:"max_bytes,omitempty"`
	Timeout     time.Duration `json:"timeout,omitempty"`
	Retries     int           `json:"retries,omitempty"`
	// Concurrency is the number of parallel Range requests for large
	// artifacts. Zero selects the default; -1 forces sequential downloads.
	Concurrency int `json:"concurrency,omitempty"`
	// StallTimeout aborts a transfer that receives no bytes for this long.
	// Zero selects the default; a negative value disables the watchdog.
	StallTimeout time.Duration `json:"stall_timeout,omitempty"`
	Proxy        string        `json:"proxy,omitempty"`
}

// Platform overrides the target platform. The zero value means the host
// platform.
type Platform struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

func (c *Config) internal(baseDir string) (*config.Config, error) {
	if c == nil {
		return nil, errors.New("nil configuration")
	}
	if c.Install.Timeout < 0 || c.Download.Timeout < 0 {
		return nil, errors.New("timeouts cannot be negative")
	}
	for i, a := range c.ManagerAdapters {
		if a.Timeout < 0 {
			return nil, fmt.Errorf("manager_adapters[%d].timeout cannot be negative", i)
		}
	}
	cfg := &config.Config{
		SchemaVersion:  config.CurrentSchemaVersion,
		AppID:          c.AppID,
		Channel:        c.Channel,
		CurrentVersion: c.CurrentVersion,
		StateDir:       c.StateDir,
		Source: config.SourceConfig{
			Type:    c.Source.Type,
			Sources: cloneSources(c.Source.Sources),
			Health: config.MirrorHealthConfig{
				FailureThreshold: c.Source.Health.FailureThreshold,
				Cooldown:         config.Duration(c.Source.Health.Cooldown),
			},
			Owner:             c.Source.Owner,
			Repo:              c.Source.Repo,
			APIBase:           c.Source.APIBase,
			TagPrefix:         c.Source.TagPrefix,
			TokenEnv:          c.Source.TokenEnv,
			IncludePrerelease: c.Source.IncludePrerelease,
			PrereleaseFilter:  cloneFilter(c.Source.PrereleaseFilter),
			ManifestURL:       c.Source.ManifestURL,
			ManifestURLs:      cloneSlice(c.Source.ManifestURLs),
			Headers:           cloneMap(c.Source.Headers),
			AssetMirrors:      cloneSlice(c.Source.AssetMirrors),
		},
		Install: config.InstallConfig{
			UpdatePolicy:    c.Install.UpdatePolicy,
			Manager:         c.Install.Manager,
			Type:            c.Install.Type,
			Path:            c.Install.Path,
			Paths:           cloneMap(c.Install.Paths),
			StripComponents: c.Install.StripComponents,
			Preserve:        cloneSlice(c.Install.Preserve),
			FileMode:        c.Install.FileMode,
			KeepBackups:     c.Install.KeepBackups,
			Command:         c.Install.Command,
			Args:            cloneSlice(c.Install.Args),
			WorkDir:         c.Install.WorkDir,
			Env:             cloneMap(c.Install.Env),
			Timeout:         config.Duration(c.Install.Timeout),
			RelaunchPath:    c.Install.RelaunchPath,
			RelaunchArgs:    cloneSlice(c.Install.RelaunchArgs),
			MacOS: config.MacOSConfig{
				RemoveQuarantine:  c.Install.MacOS.RemoveQuarantine,
				AdHocSign:         c.Install.MacOS.AdHocSign,
				AllowSignerChange: c.Install.MacOS.AllowSignerChange,
			},
		},
		Security: config.SecurityConfig{
			PublicKey:               c.Security.PublicKey,
			PublicKeyFile:           c.Security.PublicKeyFile,
			ChecksumsAsset:          c.Security.ChecksumsAsset,
			ChecksumsSignatureAsset: c.Security.ChecksumsSignatureAsset,
			AllowedHosts:            cloneSlice(c.Security.AllowedHosts),
			AllowInsecureHTTP:       c.Security.AllowInsecureHTTP,
			AllowUnverifiedAssets:   c.Security.AllowUnverifiedAssets,
		},
		Download: config.DownloadConfig{
			EnableDelta:  c.Download.EnableDelta,
			MaxBytes:     c.Download.MaxBytes,
			Timeout:      config.Duration(c.Download.Timeout),
			Retries:      c.Download.Retries,
			Concurrency:  c.Download.Concurrency,
			StallTimeout: config.Duration(c.Download.StallTimeout),
			Proxy:        c.Download.Proxy,
		},
	}
	for _, r := range c.AssetRules {
		cfg.AssetRules = append(cfg.AssetRules, config.AssetRule{
			OS: r.OS, Arch: r.Arch, Match: r.Match, Format: r.Format,
		})
	}
	for _, a := range c.ManagerAdapters {
		cfg.ManagerAdapters = append(cfg.ManagerAdapters, config.ManagerAdapterConfig{
			ID:        a.ID,
			Enabled:   a.Enabled,
			Transport: a.Transport,
			Command:   a.Command,
			Args:      cloneSlice(a.Args),
			Timeout:   config.Duration(a.Timeout),
			Env:       cloneMap(a.Env),
		})
	}
	if err := config.Prepare(cfg, baseDir); err != nil {
		return nil, err
	}
	return cfg, nil
}

func cloneMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneFilter(f *PrereleaseFilter) *config.PrereleaseFilter {
	if f == nil {
		return nil
	}
	return &config.PrereleaseFilter{Identifiers: cloneSlice(f.Identifiers), Only: f.Only}
}

func cloneSources(s []SourceConfig) []config.SourceConfig {
	if s == nil {
		return nil
	}
	out := make([]config.SourceConfig, len(s))
	for i := range s {
		out[i] = config.SourceConfig{
			Type:    s[i].Type,
			Sources: cloneSources(s[i].Sources),
			Health: config.MirrorHealthConfig{
				FailureThreshold: s[i].Health.FailureThreshold,
				Cooldown:         config.Duration(s[i].Health.Cooldown),
			},
			Owner:             s[i].Owner,
			Repo:              s[i].Repo,
			APIBase:           s[i].APIBase,
			TagPrefix:         s[i].TagPrefix,
			TokenEnv:          s[i].TokenEnv,
			IncludePrerelease: s[i].IncludePrerelease,
			PrereleaseFilter:  cloneFilter(s[i].PrereleaseFilter),
			ManifestURL:       s[i].ManifestURL,
			ManifestURLs:      cloneSlice(s[i].ManifestURLs),
			Headers:           cloneMap(s[i].Headers),
			AssetMirrors:      cloneSlice(s[i].AssetMirrors),
		}
	}
	return out
}

func cloneSlice[T any](s []T) []T {
	if s == nil {
		return nil
	}
	return append([]T(nil), s...)
}

func (p *Platform) internal() (platform.Platform, error) {
	if p == nil || (p.OS == "" && p.Arch == "") {
		return platform.Current(), nil
	}
	osName := p.OS
	arch := p.Arch
	if osName == "" || arch == "" {
		return platform.Platform{}, fmt.Errorf("platform override requires both os and arch")
	}
	return platform.Normalize(osName, arch)
}
