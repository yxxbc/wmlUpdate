package httpx

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"testing/iotest"
)

type emptyReader struct{}

func (emptyReader) Read([]byte) (int, error) { return 0, nil }

func TestReadDownloadBlock(t *testing.T) {
	buf := make([]byte, 64)
	data := bytes.Repeat([]byte("x"), len(buf))
	n, err := readDownloadBlock(t.Context(), iotest.OneByteReader(bytes.NewReader(data)), buf, nil)
	if err != nil || n != len(data) || !bytes.Equal(buf, data) {
		t.Fatalf("fragmented block: %d %v", n, err)
	}
	src := io.MultiReader(bytes.NewBufferString("partial"), iotest.ErrReader(io.ErrUnexpectedEOF))
	n, err = readDownloadBlock(t.Context(), src, buf, nil)
	if !errors.Is(err, io.ErrUnexpectedEOF) || string(buf[:n]) != "partial" {
		t.Fatalf("lost partial: %d %v", n, err)
	}
	if _, err = readDownloadBlock(t.Context(), emptyReader{}, buf, nil); !errors.Is(err, io.ErrNoProgress) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = readDownloadBlock(ctx, bytes.NewReader(data), buf, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestCompletedPartSurvivesCancellationAndRenameError(t *testing.T) {
	data := []byte("ready for verification")
	dest := filepath.Join(t.TempDir(), "artifact")
	part := dest + ".part"
	if err := os.WriteFile(part, data, 0600); err != nil {
		t.Fatal(err)
	}
	opts := DownloadOptions{Dest: dest, ExpectedSHA256: digestOf(data), ExpectedSize: int64(len(data))}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Download(ctx, http.DefaultClient, opts); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if err := os.Mkdir(dest, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := Download(t.Context(), http.DefaultClient, opts); err == nil {
		t.Fatal("expected rename error")
	}
	if err := os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	if _, err := Download(t.Context(), http.DefaultClient, opts); err != nil {
		t.Fatalf("resume without network: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(data, got) {
		t.Fatalf("recovered %q: %v", got, err)
	}
}
