package delta

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"strings"
	"testing"
)

func hash(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func TestBuildRoundTripAndReusesShiftedBytes(t *testing.T) {
	base := noise(2 << 20)
	target := make([]byte, 0, len(base)+19)
	target = append(target, base[:62000]...)
	target = append(target, []byte("inserted change set")...)
	target = append(target, base[62000:1200000]...)
	target = append(target, base[1230000:]...)
	var patch bytes.Buffer
	ctx := context.Background()
	if err := Build(ctx, bytes.NewReader(base), bytes.NewReader(target), int64(len(base)), int64(len(target)), &patch); err != nil {
		t.Fatal(err)
	}
	if patch.Len() >= len(target)/4 {
		t.Fatalf("patch is %d bytes for %d-byte target; expected content reuse after shifted boundaries", patch.Len(), len(target))
	}
	var rebuilt bytes.Buffer
	if err := Apply(ctx, bytes.NewReader(base), int64(len(base)), &patch, &rebuilt, int64(len(target)), hash(target)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(target, rebuilt.Bytes()) {
		t.Fatal("reconstructed artifact differs")
	}
}

func TestApplyRejectsIncompleteOrInvalidPatch(t *testing.T) {
	base := []byte("abcd")
	target := []byte("abXY")
	good := makePatch(copyOp(0, 2), literalOp(2, "XY"), []byte{opEnd})
	for _, tt := range []struct {
		name string
		p    []byte
		from []byte
		size int64
		dgst string
		want string
	}{
		{"unknown header", []byte("notWML\x01\x00"), base, 4, hash(target), "unsupported header"},
		{"truncated header", []byte("WML"), base, 4, hash(target), "read header"},
		{"truncated instruction", makePatch([]byte{opCopy, 0}), base, 4, hash(target), "read copy instruction"},
		{"truncated literal", makePatch(literalOp(2, "X")), base, 4, hash(target), "read payload"},
		{"zero length", makePatch(copyOp(0, 0), []byte{opEnd}), base, 4, hash(target), "instruction exceeds"},
		{"overflow offset", makePatch(copyOp(math.MaxUint64, 1), []byte{opEnd}), base, 4, hash(target), "exceeds base size"},
		{"overflow length", makePatch(copyOp(0, math.MaxUint64), []byte{opEnd}), base, 4, hash(target), "exceeds base size"},
		{"not enough bytes in base", makePatch(copyOp(2, 3), []byte{opEnd}), base, 4, hash(target), "exceeds base size"},
		{"wrong base content", good, []byte("zzyy"), 4, hash(target), "SHA-256 mismatch"},
		{"wrong target digest", good, base, 4, hash([]byte("test")), "SHA-256 mismatch"},
		{"absent target digest", good, base, 4, "", "invalid target SHA-256"},
		{"invalid target digest", good, base, 4, strings.Repeat("z", 64), "invalid target SHA-256"},
		{"short output", good, base, 5, hash(target), "target size mismatch"},
		{"oversized output", good, base, 3, hash(target), "instruction exceeds"},
		{"trailing bytes", append(bytes.Clone(good), 9), base, 4, hash(target), "trailing bytes"},
		{"missing end", good[:len(good)-1], base, 4, hash(target), "read instruction"},
		{"unknown op", makePatch([]byte{99}), base, 4, hash(target), "unknown instruction"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			err := Apply(context.Background(), bytes.NewReader(tt.from), int64(len(tt.from)), bytes.NewReader(tt.p), &out, tt.size, tt.dgst)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected %q, got %v", tt.want, err)
			}
			if int64(out.Len()) > tt.size {
				t.Fatalf("wrote %d bytes for declared size %d", out.Len(), tt.size)
			}
		})
	}
}

func TestApplyStopsOnCancellationOrWriterFailure(t *testing.T) {
	base := noise(scratchSize * 4)
	patch := makePatch(copyOp(0, uint64(len(base))), []byte{opEnd})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	failed := errors.New("disk full")
	for _, tt := range []struct {
		name  string
		ctx   context.Context
		write func([]byte) (int, error)
		want  error
	}{
		{"cancel", ctx, func(p []byte) (int, error) { cancel(); return len(p), nil }, context.Canceled},
		{"disk full", context.Background(), func([]byte) (int, error) { return 0, failed }, failed},
		{"short write", context.Background(), func([]byte) (int, error) { return 0, nil }, io.ErrShortWrite},
	} {
		t.Run(tt.name, func(t *testing.T) {
			n := 0
			w := writerFunc(func(p []byte) (int, error) { n++; return tt.write(p) })
			err := Apply(tt.ctx, bytes.NewReader(base), int64(len(base)), bytes.NewReader(patch), w, int64(len(base)), hash(base))
			if !errors.Is(err, tt.want) || n != 1 {
				t.Fatalf("writes %d, err %v, want %v", n, err, tt.want)
			}
		})
	}
}

func TestBuildRejectsShortInputAndCancellation(t *testing.T) {
	b := bytes.NewReader([]byte("bytes"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Build(ctx, b, b, 5, 5, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled builder: %v", err)
	}
	for _, sizes := range [][2]int64{{6, 5}, {5, 6}} {
		if err := Build(context.Background(), b, b, sizes[0], sizes[1], io.Discard); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("too short for sizes %v: %v", sizes, err)
		}
	}
}

func BenchmarkApply(b *testing.B) {
	for _, size := range []int{1 << 20, 64 << 20} {
		b.Run(fmt.Sprintf("%dMiB", size>>20), func(b *testing.B) {
			artifact := noise(size)
			digest := hash(artifact)
			patch := makePatch(copyOp(0, uint64(len(artifact))), []byte{opEnd})
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for b.Loop() {
				if err := Apply(context.Background(), bytes.NewReader(artifact), int64(size), bytes.NewReader(patch), io.Discard, int64(size), digest); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func FuzzApplyBounded(f *testing.F) {
	base := []byte("abcd")
	want := []byte("abXY")
	digest := hash(want)
	f.Add(makePatch(copyOp(0, 2), literalOp(2, "XY"), []byte{opEnd}))
	f.Add(makePatch(copyOp(math.MaxUint64, 2), []byte{opEnd}))
	f.Fuzz(func(t *testing.T, patch []byte) {
		var w bytes.Buffer
		err := Apply(context.Background(), bytes.NewReader(base), int64(len(base)), bytes.NewReader(patch), &w, int64(len(want)), digest)
		if w.Len() > len(want) || err == nil && !bytes.Equal(w.Bytes(), want) {
			t.Fatalf("unbounded or unverified output: size %d, err %v", w.Len(), err)
		}
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func makePatch(ops ...[]byte) []byte {
	return append([]byte(magic), bytes.Join(ops, nil)...)
}

func copyOp(offset, length uint64) []byte {
	b := []byte{opCopy}
	b = binary.LittleEndian.AppendUint64(b, offset)
	return binary.LittleEndian.AppendUint64(b, length)
}

func literalOp(length uint64, payload string) []byte {
	b := binary.LittleEndian.AppendUint64([]byte{opLiteral}, length)
	return append(b, payload...)
}

func noise(size int) []byte {
	b := make([]byte, size)
	_, _ = rand.New(rand.NewSource(42)).Read(b)
	return b
}

// Generate the base on demand so benchmark RSS does not include a 1 GiB fixture.
type zeroBase struct{}

func (zeroBase) ReadAt(p []byte, _ int64) (int, error) { clear(p); return len(p), nil }

func BenchmarkApplyGiB(b *testing.B) {
	const size = 1 << 30
	const digest = "49bc20df15e412a64472421e13fe86ff1c5165e18b2afccf160d4dc19fe68a14"
	patch := makePatch(copyOp(0, size), []byte{opEnd})
	b.SetBytes(size)
	b.ReportAllocs()
	for b.Loop() {
		if err := Apply(b.Context(), zeroBase{}, size, bytes.NewReader(patch), io.Discard, size, digest); err != nil {
			b.Fatal(err)
		}
	}
}

type offsetBase struct{ t *testing.T }

func (b offsetBase) ReadAt(p []byte, off int64) (int, error) {
	if off != 1<<32+123 {
		b.t.Fatalf("wrong offset: %d", off)
	}
	return copy(p, "data"), nil
}

func TestApplyBeyondFourGiB(t *testing.T) {
	patch := makePatch(copyOp(1<<32+123, 4), []byte{opEnd})
	var out bytes.Buffer
	if err := Apply(t.Context(), offsetBase{t}, 1<<32+127, bytes.NewReader(patch), &out, 4, hash([]byte("data"))); err != nil || out.String() != "data" {
		t.Fatalf("got %q: %v", out.String(), err)
	}
}
