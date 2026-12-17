package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneDownloads(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	write := func(name string, age time.Duration) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("artifact"), 0o600); err != nil {
			t.Fatal(err)
		}
		mod := now.Add(-age)
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
		return path
	}

	var newest []string
	for i := 0; i < 4; i++ {
		newest = append(newest, write(fmt.Sprintf("sha-%d__app.zip", i), time.Duration(i+1)*time.Hour))
	}
	recent := write("sha-recent__app.zip", 12*time.Hour)
	old := write("sha-old__app.zip", 30*time.Hour)
	stalePart := write("sha-stale__app.zip.part", 8*24*time.Hour)
	freshPart := write("sha-fresh__app.zip.part", time.Hour)
	if err := os.Mkdir(filepath.Join(dir, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}

	pruneDownloads(t.Context(), dir)

	for _, path := range newest {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("newest artifact was removed: %v", err)
		}
	}
	if _, err := os.Stat(recent); err != nil {
		t.Errorf("artifact within the grace period was removed: %v", err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("old artifact was kept: %v", err)
	}
	if _, err := os.Stat(stalePart); !os.IsNotExist(err) {
		t.Errorf("stale partial download was kept: %v", err)
	}
	if _, err := os.Stat(freshPart); err != nil {
		t.Errorf("fresh partial download was removed: %v", err)
	}
	if info, err := os.Stat(filepath.Join(dir, "nested")); err != nil || !info.IsDir() {
		t.Errorf("subdirectory was removed: %v", err)
	}
}

func TestPruneDownloadsMissingDir(t *testing.T) {
	pruneDownloads(t.Context(), filepath.Join(t.TempDir(), "missing"))
}

func TestCancelledCacheVerificationPreservesFile(t *testing.T) {
	fx := newFixture(t)
	fx.cfg.Download.Retries = 0
	e := fx.engine(t)
	chk, err := e.CheckDetailed(t.Context(), "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	path, _, err := e.download(t.Context(), chk)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err = e.download(ctx, chk); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err = os.Stat(path); err != nil {
		t.Fatal(err)
	}
	chk.Asset.Size++
	if _, _, err = e.download(t.Context(), chk); err == nil {
		t.Fatal("accepted cache entry with wrong declared size")
	}
}

func BenchmarkPruneDownloads(b *testing.B) {
	dir := b.TempDir()
	for i := range 10000 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), nil, 0600); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		pruneDownloads(b.Context(), dir)
	}
}

func TestPruneDownloadsAcrossBatches(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().Add(-48 * time.Hour)
	const count = 300
	for i := range count {
		path := filepath.Join(dir, fmt.Sprintf("%03d", i))
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		mod := now.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	pruneDownloads(ctx, dir)
	if files, err := os.ReadDir(dir); err != nil || len(files) != count {
		t.Fatalf("cancelled prune: %d %v", len(files), err)
	}
	pruneDownloads(t.Context(), dir)
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != keepDownloadArtifacts {
		t.Fatalf("kept %d: %v", len(files), err)
	}
	for i, f := range files {
		if f.Name() != fmt.Sprint(count-keepDownloadArtifacts+i) {
			t.Fatal(f.Name())
		}
	}
}
