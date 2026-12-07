package bufcopy

import (
	"bytes"
	"io"
	"testing"
)

func TestCopy(t *testing.T) {
	src := bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB
	var dst bytes.Buffer
	n, err := Copy(&dst, bytes.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	if n != int64(len(src)) || !bytes.Equal(dst.Bytes(), src) {
		t.Fatalf("copied %d bytes, equal=%v", n, bytes.Equal(dst.Bytes(), src))
	}
}

func TestCopyIgnoresWriterTo(t *testing.T) {
	src := &writerToFail{t: t, data: bytes.NewReader([]byte("payload"))}
	var dst bytes.Buffer
	if _, err := Copy(&dst, src); err != nil {
		t.Fatal(err)
	}
	if dst.String() != "payload" {
		t.Fatalf("got %q", dst.String())
	}
}

type writerToFail struct {
	t    *testing.T
	data io.Reader
}

func (w *writerToFail) Read(p []byte) (int, error) { return w.data.Read(p) }

func (w *writerToFail) WriteTo(io.Writer) (int64, error) {
	w.t.Error("WriterTo was used instead of the pooled buffer")
	return 0, nil
}
