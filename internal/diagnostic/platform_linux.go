//go:build linux

package diagnostic

import (
	"fmt"
	"syscall"
)

func verifyCgroup2(path string) error {
	const cgroup2Magic = 0x63677270
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return fmt.Errorf("inspect cgroup filesystem: %w", err)
	}
	if stat.Type != cgroup2Magic {
		return fmt.Errorf("%s is not on a cgroup v2 filesystem", path)
	}
	return nil
}
