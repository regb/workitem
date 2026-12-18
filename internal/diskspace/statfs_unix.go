//go:build unix

package diskspace

import "syscall"

func statfs(path string) (Usage, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return Usage{}, err
	}
	var info syscall.Stat_t
	if err := syscall.Stat(path, &info); err != nil {
		return Usage{}, err
	}
	return Usage{Device: uint64(info.Dev), Free: uint64(st.Bavail) * uint64(st.Bsize), Total: uint64(st.Blocks) * uint64(st.Bsize)}, nil
}
