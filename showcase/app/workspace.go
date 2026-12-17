package main

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	wmlupdate "github.com/yxxbc/wmlUpdate"
)

const (
	defaultPayloadSize = 768 << 10
	defaultThrottleBps = 384 << 10
)

// WorkspaceOptions tunes the ephemeral demo workspace (tests use a small
// payload and no throttling).
type WorkspaceOptions struct {
	PayloadSize    int
	ThrottleBytes  int64
	AppID          string
	Channel        string
	CurrentVersion string
	TargetVersion  string
}

// FaultSpec returns the command used by command-installer drill scenarios.
type FaultSpec struct {
	Command string
	Args    []string
	Env     map[string]string
}

// Workspace owns the throwaway feed, install target and state directory.
type Workspace struct {
	Root           string
	Target         string
	StateDir       string
	FeedDir        string
	FeedBaseURL    string
	AppID          string
	Channel        string
	CurrentVersion string
	TargetVersion  string
	PublicKey      string
	Throttle       int64
	payloadSize    int

	privateKey ed25519.PrivateKey

	// FaultRunner builds the failing installer command for drill scenarios.
	// The default re-executes this showcase binary in __fault_install mode.
	FaultRunner func(mode, target string) FaultSpec
}

type manifestAsset struct {
	Name   string `json:"name"`
	OS     string `json:"os,omitempty"`
	Arch   string `json:"arch,omitempty"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Format string `json:"format,omitempty"`
}

type demoManifest struct {
	SchemaVersion int             `json:"schema_version"`
	AppID         string          `json:"app_id"`
	Channel       string          `json:"channel"`
	Version       string          `json:"version"`
	PublishedAt   string          `json:"published_at,omitempty"`
	Notes         string          `json:"notes,omitempty"`
	Mandatory     bool            `json:"mandatory,omitempty"`
	Assets        []manifestAsset `json:"assets"`
}

// NewWorkspace creates the demo directory tree and signed feeds.
func NewWorkspace(root string, opts WorkspaceOptions) (*Workspace, error) {
	if opts.PayloadSize <= 0 {
		opts.PayloadSize = defaultPayloadSize
	}
	if opts.AppID == "" {
		opts.AppID = "com.wml.showcase"
	}
	if opts.Channel == "" {
		opts.Channel = "stable"
	}
	if opts.CurrentVersion == "" {
		opts.CurrentVersion = "1.0.0"
	}
	if opts.TargetVersion == "" {
		opts.TargetVersion = "2.0.0"
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	w := &Workspace{
		Root:           root,
		Target:         filepath.Join(root, "app"),
		StateDir:       filepath.Join(root, "state"),
		FeedDir:        filepath.Join(root, "feed"),
		AppID:          opts.AppID,
		Channel:        opts.Channel,
		CurrentVersion: opts.CurrentVersion,
		TargetVersion:  opts.TargetVersion,
		Throttle:       opts.ThrottleBytes,
		payloadSize:    opts.PayloadSize,
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate demo signing key: %w", err)
	}
	w.privateKey = priv
	w.PublicKey = base64.StdEncoding.EncodeToString(pub)
	w.FaultRunner = func(mode, target string) FaultSpec {
		exe, err := os.Executable()
		if err != nil {
			exe = os.Args[0]
		}
		return FaultSpec{Command: exe, Args: []string{"__fault_install", mode, target}}
	}
	if err := w.prepareFeeds(); err != nil {
		return nil, err
	}
	if _, err := w.Reset(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *Workspace) prepareFeeds() error {
	if err := os.RemoveAll(w.FeedDir); err != nil {
		return err
	}
	goodArchive, err := buildArchive(map[string][]byte{
		"VERSION":      []byte(w.TargetVersion + "\n"),
		"showcase.txt": []byte("WML Showcase " + w.TargetVersion + "\n"),
		"payload.bin":  randomBytes(w.payloadSize),
	})
	if err != nil {
		return err
	}
	goodBytes := goodArchive
	goodSum := sha256.Sum256(goodBytes)
	goodHash := hex.EncodeToString(goodSum[:])

	oldArchive, err := buildArchive(map[string][]byte{
		"VERSION":      []byte(w.CurrentVersion + "\n"),
		"showcase.txt": []byte("WML Showcase " + w.CurrentVersion + "\n"),
	})
	if err != nil {
		return err
	}
	oldSum := sha256.Sum256(oldArchive)
	oldHash := hex.EncodeToString(oldSum[:])

	newAsset := fmt.Sprintf("wml-showcase-%s.zip", w.TargetVersion)
	oldAsset := fmt.Sprintf("wml-showcase-%s.zip", w.CurrentVersion)

	asset := func(name, url, sum string, size int64) manifestAsset {
		return manifestAsset{
			Name: name, OS: runtime.GOOS, Arch: runtime.GOARCH,
			URL: url, SHA256: sum, Size: size, Format: "zip",
		}
	}
	manifestFor := func(version, notes, assetName, assetURL, hash string, size int64) ([]byte, []byte, error) {
		m := demoManifest{
			SchemaVersion: 1,
			AppID:         w.AppID,
			Channel:       w.Channel,
			Version:       version,
			PublishedAt:   time.Now().UTC().Format(time.RFC3339),
			Notes:         notes,
			Assets:        []manifestAsset{asset(assetName, assetURL, hash, size)},
		}
		raw, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return nil, nil, err
		}
		raw = append(raw, '\n')
		sig := ed25519.Sign(w.privateKey, raw)
		sigText := append([]byte(base64.StdEncoding.EncodeToString(sig)), '\n')
		return raw, sigText, nil
	}

	newManifest, newSig, err := manifestFor(
		w.TargetVersion,
		"WML Showcase 演示更新："+w.TargetVersion+" · 保留 data/** 用户数据",
		newAsset, newAsset, goodHash, int64(len(goodBytes)),
	)
	if err != nil {
		return err
	}
	oldManifest, oldSig, err := manifestFor(
		w.CurrentVersion,
		"当前版本已是最新",
		oldAsset, oldAsset, oldHash, int64(len(oldArchive)),
	)
	if err != nil {
		return err
	}

	tampered := append([]byte(nil), goodBytes...)
	if len(tampered) > 16 {
		tampered[len(tampered)/3] ^= 0x5a
		tampered[len(tampered)/2] ^= 0xa5
	}

	for _, s := range scenarios {
		dir := filepath.Join(w.FeedDir, s.ID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		var manifestBytes, sigBytes []byte
		var assetName string
		var assetBytes []byte
		switch s.ID {
		case "uptodate":
			manifestBytes, sigBytes = oldManifest, oldSig
			assetName, assetBytes = oldAsset, oldArchive
		case "integrity":
			manifestBytes, sigBytes = newManifest, newSig
			assetName, assetBytes = newAsset, tampered
		default:
			manifestBytes, sigBytes = newManifest, newSig
			assetName, assetBytes = newAsset, goodBytes
		}
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), manifestBytes, 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "manifest.json.sig"), sigBytes, 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, assetName), assetBytes, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func buildArchive(files map[string][]byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	// Deterministic order keeps the asset stable between runs.
	order := []string{"VERSION", "showcase.txt", "payload.bin"}
	for _, name := range order {
		data, ok := files[name]
		if !ok {
			continue
		}
		h := &zip.FileHeader{Name: name, Method: zip.Store}
		h.SetMode(0o644)
		w, err := zw.CreateHeader(h)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		// crypto/rand should not fail; fall back to a deterministic pattern.
		for i := range b {
			b[i] = byte((i*31 + 7) % 251)
		}
	}
	return b
}

// Reset restores the temporary target to the seeded version and clears the
// updater state directory. It is called only while no update task is running.
func (w *Workspace) Reset() (string, error) {
	if err := os.RemoveAll(w.Target); err != nil {
		return "", fmt.Errorf("reset target: %w", err)
	}
	if err := os.RemoveAll(w.StateDir); err != nil {
		return "", fmt.Errorf("reset state dir: %w", err)
	}
	// SDK backups and staging directories are siblings of the install target.
	// A new demo session starts clean, so remove prior siblings as well.
	parent := filepath.Dir(w.Target)
	if entries, err := os.ReadDir(parent); err == nil {
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".wml-update-") {
				_ = os.RemoveAll(filepath.Join(parent, name))
			}
		}
	}
	if err := os.MkdirAll(filepath.Join(w.Target, "data"), 0o755); err != nil {
		return "", err
	}
	if err := os.MkdirAll(w.StateDir, 0o755); err != nil {
		return "", err
	}
	files := map[string]string{
		"VERSION":         w.CurrentVersion + "\n",
		"showcase.txt":    "WML Showcase " + w.CurrentVersion + "\n",
		"data/user.json":  "{\"theme\":\"light\",\"keep\":\"user data\"}\n",
		"legacy-only.txt": "only present in the seeded version\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(w.Target, filepath.FromSlash(name)), []byte(content), 0o644); err != nil {
			return "", err
		}
	}
	return w.CurrentVersion, nil
}

// ReadInstalledVersion reads the target's VERSION marker.
func (w *Workspace) ReadInstalledVersion() (string, error) {
	data, err := os.ReadFile(filepath.Join(w.Target, "VERSION"))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func (w *Workspace) feedURL(scenarioID string) (string, error) {
	if strings.TrimSpace(w.FeedBaseURL) == "" {
		return "", errors.New("feed server is not running")
	}
	return strings.TrimRight(w.FeedBaseURL, "/") + "/" + scenarioID + "/manifest.json", nil
}

// ConfigFor builds the public SDK configuration for a scenario and stage.
// stage is "download" (external, verify only) or "install".
func (w *Workspace) ConfigFor(scenario Scenario, stage string) (*wmlupdate.Config, error) {
	manifestURL, err := w.feedURL(scenario.ID)
	if err != nil {
		return nil, err
	}
	cfg := &wmlupdate.Config{
		AppID:   w.AppID,
		Channel: w.Channel,
		Source: wmlupdate.SourceConfig{
			Type:        wmlupdate.SourceStatic,
			ManifestURL: manifestURL,
		},
		AssetRules: []wmlupdate.AssetRule{{
			OS: runtime.GOOS, Arch: runtime.GOARCH, Match: "*.zip", Format: "zip",
		}},
		StateDir: w.StateDir,
		Security: wmlupdate.SecurityConfig{PublicKey: w.PublicKey},
		Download: wmlupdate.DownloadConfig{
			Concurrency: -1,
			Retries:     1,
			Timeout:     20 * time.Second,
		},
		Install: wmlupdate.InstallConfig{Type: wmlupdate.InstallExternal},
	}
	if stage != "install" {
		return cfg, nil
	}
	switch scenario.installType {
	case "command":
		spec := w.faultSpec(scenario.faultMode, w.Target)
		if spec.Command == "" {
			return nil, errors.New("fault installer command is empty")
		}
		cfg.Install = wmlupdate.InstallConfig{
			Type:    wmlupdate.InstallCommand,
			Path:    w.Target,
			Command: spec.Command,
			Args:    append([]string(nil), spec.Args...),
			Env:     cloneStrings(spec.Env),
			Timeout: 10 * time.Second,
		}
	default:
		cfg.Install = wmlupdate.InstallConfig{
			Type:        wmlupdate.InstallDirectory,
			Path:        w.Target,
			Preserve:    []string{"data/**"},
			KeepBackups: 2,
		}
	}
	return cfg, nil
}

func (w *Workspace) faultSpec(mode, target string) FaultSpec {
	if w.FaultRunner != nil {
		return w.FaultRunner(mode, target)
	}
	return FaultSpec{}
}

func cloneStrings(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
