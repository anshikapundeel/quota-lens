//go:build !linux

package diagnostic

import "errors"

func verifyCgroup2(string) error {
	return errors.New("live capture requires Linux cgroup v2; saved captures can be replayed here")
}
