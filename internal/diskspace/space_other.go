//go:build !linux && !darwin && !windows

package diskspace

import "errors"

func available(string) (uint64, error) { return 0, errors.ErrUnsupported }
