//go:build !windows

package lab

import "os"

func canTestReadOnly() bool { return os.Geteuid() != 0 }
