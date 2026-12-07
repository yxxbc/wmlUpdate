// Package bufcopy provides pooled buffered copying for artifact-sized files.
//
// It exists because io.Copy allocates a 32 KiB buffer per call: extracting an
// archive with thousands of entries or hashing a multi-gigabyte artifact then
// churns allocations and syscalls. A shared pool keeps the working set small
// while reducing read/write calls by an order of magnitude.
package bufcopy

import (
	"io"
	"sync"
)

const bufferSize = 512 << 10

var pool = sync.Pool{
	New: func() any {
		b := make([]byte, bufferSize)
		return &b
	},
}

// Copy behaves like io.Copy but uses a pooled buffer. Both sides are hidden
// behind minimal interfaces so the standard library cannot silently bypass the
// buffer via WriterTo or ReaderFrom. That is desirable here: these copies are
// between an archive/hash stream and a file, where a large userspace buffer is
// faster than per-chunk syscalls.
func Copy(dst io.Writer, src io.Reader) (int64, error) {
	buf := pool.Get().(*[]byte)
	defer pool.Put(buf)
	return io.CopyBuffer(struct{ io.Writer }{dst}, struct{ io.Reader }{src}, *buf)
}
