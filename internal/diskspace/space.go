// Package diskspace performs best-effort capacity checks, not reservations.
// A filesystem that cannot report free space still gets the normal write checks.
package diskspace

import (
	"fmt"
	"syscall"
)

// Budget tracks estimated file payload bytes on one staging volume. A single
// extraction need not query the filesystem for every small archive entry.
type Budget struct {
	remaining uint64
	checked   bool
}

func (b *Budget) Consume(dir string, size uint64) error {
	if size == 0 {
		return nil
	}
	if !b.checked || size > b.remaining {
		free, err := available(dir)
		if err != nil {
			// Unknown capacity is not the same as a full volume.
			free = ^uint64(0)
		}
		b.remaining, b.checked = free, true
	}
	if size > b.remaining {
		return fmt.Errorf("insufficient disk space in %s: need %d bytes, available %d: %w", dir, size, b.remaining, syscall.ENOSPC)
	}
	b.remaining -= size
	return nil
}

// Check tests a known additional byte requirement in an existing directory.
func Check(dir string, size uint64) error {
	var b Budget
	return b.Consume(dir, size)
}
