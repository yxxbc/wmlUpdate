// Package delta reconstructs one immutable artifact from another using bounded
// copy and literal instructions. It never reads or modifies an installed app.
package delta

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
)

// Format identifies the on-wire codec in release metadata.
const Format = "wml-copy-v1"

const (
	magic       = "WMLD\x01\x00\x00\x00"
	opEnd       = 0
	opCopy      = 1
	opLiteral   = 2
	maxOps      = 1 << 20
	scratchSize = 64 << 10
)

// Apply reconstructs an artifact into caller-owned scratch storage. The caller
// must authenticate the patch and base independently before calling Apply, and
// discard out on any error. Apply checks the exact target size and SHA-256.
func Apply(ctx context.Context, base io.ReaderAt, baseSize int64, patch io.Reader, out io.Writer, targetSize int64, targetSHA256 string) error {
	if baseSize < 0 || targetSize < 0 {
		return fmt.Errorf("delta: negative artifact size")
	}
	var want [sha256.Size]byte
	if len(targetSHA256) != hex.EncodedLen(len(want)) {
		return fmt.Errorf("delta: invalid target SHA-256")
	}
	if _, err := hex.Decode(want[:], []byte(targetSHA256)); err != nil {
		return fmt.Errorf("delta: invalid target SHA-256: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	r := bufio.NewReader(patch)
	var header [16]byte
	if _, err := io.ReadFull(r, header[:len(magic)]); err != nil {
		return fmt.Errorf("delta: read header: %w", err)
	}
	if string(header[:len(magic)]) != magic {
		return fmt.Errorf("delta: unsupported header")
	}

	digest := sha256.New()
	var written int64
	var copySection io.SectionReader
	buf := make([]byte, min(targetSize, scratchSize))
	for count := 0; ; count++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		op, err := r.ReadByte()
		if err != nil {
			return fmt.Errorf("delta: read instruction: %w", err)
		}
		if op == opEnd {
			break
		}
		if count >= maxOps {
			return fmt.Errorf("delta: too many instructions")
		}

		var src io.Reader
		var n uint64
		switch op {
		case opCopy:
			if _, err := io.ReadFull(r, header[:]); err != nil {
				return fmt.Errorf("delta: read copy instruction: %w", err)
			}
			offset := binary.LittleEndian.Uint64(header[:8])
			n = binary.LittleEndian.Uint64(header[8:])
			if offset > uint64(baseSize) || n > uint64(baseSize)-offset {
				return fmt.Errorf("delta: copy exceeds base size")
			}
			copySection = *io.NewSectionReader(base, int64(offset), int64(n))
			src = &copySection
		case opLiteral:
			if _, err := io.ReadFull(r, header[:8]); err != nil {
				return fmt.Errorf("delta: read literal instruction: %w", err)
			}
			n = binary.LittleEndian.Uint64(header[:8])
			src = r
		default:
			return fmt.Errorf("delta: unknown instruction %d", op)
		}
		if n == 0 || n > uint64(targetSize-written) {
			return fmt.Errorf("delta: instruction exceeds target size or is empty")
		}
		for remaining := int64(n); remaining > 0; {
			if err := ctx.Err(); err != nil {
				return err
			}
			chunk := buf[:min(int64(len(buf)), remaining)]
			if _, err := io.ReadFull(src, chunk); err != nil {
				return fmt.Errorf("delta: read payload: %w", err)
			}
			if err := writeAll(out, chunk); err != nil {
				return fmt.Errorf("delta: write output: %w", err)
			}
			_, _ = digest.Write(chunk)
			remaining -= int64(len(chunk))
		}
		written += int64(n)
	}
	if written != targetSize {
		return fmt.Errorf("delta: target size mismatch")
	}
	if _, err := r.ReadByte(); err != io.EOF {
		if err != nil {
			return fmt.Errorf("delta: check end of stream: %w", err)
		}
		return fmt.Errorf("delta: trailing bytes")
	}
	var got [sha256.Size]byte
	if subtle.ConstantTimeCompare(digest.Sum(got[:0]), want[:]) != 1 {
		return fmt.Errorf("delta: target SHA-256 mismatch")
	}
	return nil
}

func writeAll(w io.Writer, p []byte) error {
	n, err := w.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	return err
}
