package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/bufcopy"
	"github.com/yxxbc/wmlUpdate/internal/delta"
	"github.com/yxxbc/wmlUpdate/internal/deltaindex"
	"github.com/yxxbc/wmlUpdate/internal/diskspace"
	"github.com/yxxbc/wmlUpdate/internal/httpx"
	"github.com/yxxbc/wmlUpdate/internal/manifest"
)

func (e *Engine) tryDelta(ctx context.Context, chk *Check, downloads, dest string) error {
	rel, asset := chk.Release, chk.Asset
	pub, err := e.cfg.PublicKey()
	if err != nil || len(pub) == 0 {
		return errors.New("delta requires a configured signing key")
	}
	u, err := url.Parse(rel.DeltaIndexURL)
	if err != nil {
		return err
	}
	sigURL, err := manifest.SignatureURL(u.String())
	if err != nil {
		return err
	}
	// Optional metadata must not delay the full download indefinitely.
	metaCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	body, _, status, err := httpx.GetBytes(metaCtx, e.client, u.String(), rel.DeltaHeaders, deltaindex.MaxBytes, 0)
	if err != nil || status != http.StatusOK {
		return errors.New("delta index unavailable")
	}
	data, _, status, err := httpx.GetBytes(metaCtx, e.client, sigURL, rel.DeltaHeaders, 4096, 0)
	if err != nil || status != http.StatusOK {
		return errors.New("delta signature unavailable")
	}
	if err := manifest.Verify(body, string(data), pub); err != nil {
		return err
	}
	idx, err := deltaindex.Parse(body)
	if err != nil || idx.AppID != e.cfg.AppID || !strings.EqualFold(idx.Channel, e.cfg.Channel) || idx.Version != rel.Version.String() {
		return errors.New("delta index does not match checked release")
	}
	cancel()
	// A fixed savings floor avoids consuming both CPU and nearly a full download.
	limit := asset.Size - asset.Size/4
	var best *deltaindex.Entry
	for i := range idx.Entries {
		p := &idx.Entries[i]
		if p.Format != delta.Format || p.From != chk.Current.String() ||
			!strings.EqualFold(p.TargetSHA256, asset.SHA256) || p.Size >= limit ||
			(best != nil && p.Size >= best.Size) {
			continue
		}
		if fi, err := os.Lstat(deltaBasePath(downloads, *p)); err == nil && fi.Mode().IsRegular() {
			best = p
		}
	}
	if best == nil {
		return errors.New("no suitable delta for the installed version")
	}
	patchURL, err := u.Parse(best.URL)
	if err != nil || patchURL.User != nil || patchURL.Fragment != "" {
		return errors.New("invalid delta URL")
	}
	headers := rel.DeltaHeaders
	if !strings.EqualFold(u.Host, patchURL.Host) {
		headers = nil
	}
	// Only one paid patch attempt per update; any failure falls back to full.
	return e.reconstructDelta(ctx, deltaBasePath(downloads, *best), dest, patchURL.String(), headers, *best, asset.Size)
}

func deltaBasePath(dir string, p deltaindex.Entry) string {
	return filepath.Join(dir, strings.ToLower(p.BaseSHA256)+"__"+sanitizeFilename(p.BaseName))
}

func (e *Engine) reconstructDelta(ctx context.Context, basePath, dest, rawURL string, headers map[string]string, p deltaindex.Entry, targetSize int64) error {
	fi, err := os.Lstat(basePath)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > e.cfg.Download.MaxBytes {
		return errors.New("invalid cached delta base")
	}
	// The patch and reconstructed target coexist. Let the normal full
	// download path retry with its smaller requirement if this cannot fit.
	if err := diskspace.Check(filepath.Dir(dest), uint64(targetSize)+uint64(p.Size)); err != nil {
		return err
	}
	base, err := os.Open(basePath)
	if err != nil {
		return err
	}
	defer base.Close()
	h := sha256.New()
	if _, err := bufcopy.CopyContext(ctx, h, base); err != nil || !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), p.BaseSHA256) {
		return errors.New("cached delta base hash mismatch")
	}
	work, err := os.MkdirTemp(filepath.Dir(dest), ".delta-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	patchPath := filepath.Join(work, "patch")
	if _, err := httpx.Download(ctx, e.client, httpx.DownloadOptions{
		URL: rawURL, Headers: headers, Dest: patchPath, ExpectedSHA256: p.SHA256, ExpectedSize: p.Size,
		MaxBytes: p.Size, Retries: 0, Progress: func(current, total int64) { e.emitProgress("download", current, total) },
	}); err != nil {
		return err
	}
	patch, err := os.Open(patchPath)
	if err != nil {
		return err
	}
	defer patch.Close()
	staged := filepath.Join(work, "artifact")
	out, err := os.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	applyErr := delta.Apply(ctx, base, fi.Size(), patch, out, targetSize, p.TargetSHA256)
	if applyErr == nil {
		applyErr = out.Sync()
	}
	closeErr := out.Close()
	if err := errors.Join(applyErr, closeErr, ctx.Err()); err != nil {
		return err
	}
	if err := os.Rename(staged, dest); err != nil {
		return err
	}
	_ = os.Remove(dest + ".part")
	return nil
}
