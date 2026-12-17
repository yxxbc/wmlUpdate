package delta

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
)

const (
	minChunkBytes = 8 << 10
	maxChunkBytes = 128 << 10
	chunkMask     = (1 << 14) - 1
	maxIndex      = 1 << 16
)

// Build emits a patch from base to target. The release pipeline should publish
// it only if it is meaningfully smaller than the target and sign metadata
// containing the SHA-256 of all three artifacts.
func Build(ctx context.Context, base, target io.ReaderAt, baseSize, targetSize int64, out io.Writer) error {
	if baseSize < 0 || targetSize < 0 {
		return fmt.Errorf("delta: negative artifact size")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	index := make(map[[sha256.Size]byte]int64, int(min(baseSize/(minChunkBytes*3), maxIndex)))
	b := newChunker(base, baseSize)
	var offset int64
	for b.left != 0 && len(index) < maxIndex {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk, err := b.next()
		if err != nil {
			return fmt.Errorf("delta: read base: %w", err)
		}
		index[sha256.Sum256(chunk)] = offset
		offset += int64(len(chunk))
	}

	w := bufio.NewWriterSize(out, scratchSize)
	if _, err := w.WriteString(magic); err != nil {
		return err
	}
	var h [17]byte
	// Base and target are scanned sequentially; reuse both chunk buffers.
	t := b
	t.r.Reset(io.NewSectionReader(target, 0, targetSize))
	t.left = targetSize
	for count := 0; t.left != 0; count++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if count >= maxOps {
			return fmt.Errorf("delta: too many instructions")
		}
		chunk, err := t.next()
		if err != nil {
			return fmt.Errorf("delta: read target: %w", err)
		}
		if source, ok := index[sha256.Sum256(chunk)]; ok {
			h[0] = opCopy
			binary.LittleEndian.PutUint64(h[1:9], uint64(source))
			binary.LittleEndian.PutUint64(h[9:], uint64(len(chunk)))
			if err := writeAll(w, h[:]); err != nil {
				return err
			}
		} else {
			h[0] = opLiteral
			binary.LittleEndian.PutUint64(h[1:9], uint64(len(chunk)))
			if err := writeAll(w, h[:9]); err != nil {
				return err
			}
			if err := writeAll(w, chunk); err != nil {
				return err
			}
		}
	}
	if err := w.WriteByte(opEnd); err != nil {
		return err
	}
	return w.Flush()
}

// Content-defined boundaries let unchanged bytes become reusable again after
// an insertion shifts them relative to fixed offsets.
type chunker struct {
	r    *bufio.Reader
	data []byte
	left int64
}

func newChunker(r io.ReaderAt, size int64) *chunker {
	return &chunker{r: bufio.NewReaderSize(io.NewSectionReader(r, 0, size), scratchSize), data: make([]byte, maxChunkBytes), left: size}
}

func (c *chunker) next() ([]byte, error) {
	var roll uint64
	limit := int(min(c.left, maxChunkBytes))
	for i := range limit {
		b, err := c.r.ReadByte()
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
		c.data[i] = b
		roll = (roll << 1) + gear[b]
		if i+1 >= minChunkBytes && roll&chunkMask == 0 {
			limit = i + 1
			break
		}
	}
	c.left -= int64(limit)
	return c.data[:limit], nil
}

// The gear table only chooses boundaries. SHA-256 identifies reusable chunks.
var gear = func() (out [256]uint64) {
	x := uint64(0x9e3779b97f4a7c15)
	for i := range out {
		x ^= x >> 12
		x ^= x << 25
		x ^= x >> 27
		out[i] = x * 2685821657736338717
	}
	return out
}()
