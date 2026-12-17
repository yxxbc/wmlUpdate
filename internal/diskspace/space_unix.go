//go:build linux || darwin

package diskspace

import "golang.org/x/sys/unix"

func available(dir string) (uint64, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(dir, &stat); err != nil {
		return 0, err
	}
	blocks, size := uint64(stat.Bavail), uint64(stat.Bsize)
	if size == 0 || blocks > ^uint64(0)/size {
		return 0, unix.EOVERFLOW
	}
	return blocks * size, nil
}
