package process

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// macOS process details come from the kernel through sysctl, never from a
// ps subprocess: a daemon pays a fork of its whole heap for each spawn.

const (
	ctlKern       = 1
	kernArgmax    = 8
	kernProc      = 14
	kernProcAll   = 0
	kernProcPID   = 1
	kernProcargs2 = 49

	// p_stat values from <sys/proc.h>.
	procStopped = 4
	procZombie  = 5
)

// sysctl reads a numeric MIB into buf and returns the length read. It avoids
// x/sys's name lookup, an extra sysctl per call, and its buffer allocation.
func sysctl(mib []int32, buf unsafe.Pointer, size uintptr) (uintptr, error) {
	n := size
	_, _, errno := unix.Syscall6(unix.SYS_SYSCTL, uintptr(unsafe.Pointer(&mib[0])), uintptr(len(mib)), uintptr(buf), uintptr(unsafe.Pointer(&n)), 0, 0)
	if errno != 0 {
		return 0, errno
	}
	return n, nil
}

// darwinProcess reads one process. A missing process reads as an empty table.
func darwinProcess(pid int) (map[int]Info, error) {
	var kinfo unix.KinfoProc
	n, err := sysctl([]int32{ctlKern, kernProc, kernProcPID, int32(pid)}, unsafe.Pointer(&kinfo), unix.SizeofKinfoProc)
	if err != nil {
		return nil, fmt.Errorf("inspect process %d: %w", pid, err)
	}
	if n == 0 {
		return map[int]Info{}, nil
	}
	if n != unix.SizeofKinfoProc {
		return nil, fmt.Errorf("inspect process %d: short kernel record", pid)
	}
	info := darwinInfo(&kinfo)
	info.Cmdline = darwinArgs(pid)
	return map[int]Info{pid: info}, nil
}

// darwinSnapshot reads the whole process table in one sysctl. Its entries
// carry no command line, which costs a sysctl per process; lookups fill it in
// for the processes they return.
func darwinSnapshot() (map[int]Info, error) {
	kinfos, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, fmt.Errorf("inspect processes: %w", err)
	}
	infos := make(map[int]Info, len(kinfos))
	for k := range kinfos {
		info := darwinInfo(&kinfos[k])
		infos[info.PID] = info
	}
	return infos, nil
}

// darwinCommandLine fills in a table entry's command line.
func darwinCommandLine(info Info) Info {
	if info.Cmdline == nil {
		info.Cmdline = darwinArgs(info.PID)
	}
	return info
}

func darwinInfo(k *unix.KinfoProc) Info {
	start := time.Unix(k.Proc.P_starttime.Sec, 0)
	info := Info{
		PID:     int(k.Proc.P_pid),
		PPID:    int(k.Eproc.Ppid),
		PGRP:    int(k.Eproc.Pgid),
		Command: unix.ByteSliceToString(k.Proc.P_comm[:]),
	}
	info.StartTime = startIdentity(startText(start))
	// ps prints Z and T from the kernel's state and a letter from the Mach
	// thread states otherwise; callers only distinguish the first two.
	switch k.Proc.P_stat {
	case procZombie:
		info.State = "Z"
	case procStopped:
		info.State = "T"
	default:
		info.State = "R"
	}
	return info
}

// arguments holds kern.procargs2 reads: one kern.argmax buffer kept for the
// life of the process, since each read needs one that large and a fresh one
// would be allocated and cleared each time.
var arguments struct {
	sync.Mutex
	buf []byte
}

// procargs2 calls read with a process's kern.procargs2: argc, then the
// executable path, then argv and the environment. The bytes are only valid
// during the call.
func procargs2(pid int, read func([]byte) error) error {
	arguments.Lock()
	defer arguments.Unlock()
	if arguments.buf == nil {
		size, err := unix.SysctlUint32("kern.argmax")
		if err != nil || size == 0 {
			size = 1 << 20
		}
		arguments.buf = make([]byte, size)
	}
	n, err := sysctl([]int32{ctlKern, kernProcargs2, int32(pid)}, unsafe.Pointer(&arguments.buf[0]), uintptr(len(arguments.buf)))
	if err != nil {
		return err
	}
	return read(arguments.buf[:n])
}

// darwinArgs reads a process's argv, or nil when the kernel does not show
// it: another user's process, a zombie, or a process that has exited.
func darwinArgs(pid int) []string {
	var args []string
	_ = procargs2(pid, func(data []byte) error {
		args, _ = splitArguments(data)
		return nil
	})
	return args
}

// darwinEnvironmentVariable reads a variable of a process's environment,
// which follows its argv. The kernel leaves it out for programs protected by
// the system.
func darwinEnvironmentVariable(pid int, name string) (string, error) {
	var value string
	shown := false
	err := procargs2(pid, func(data []byte) error {
		_, environment := splitArguments(data)
		value, shown = environmentVariable(environment, name)
		return nil
	})
	if err != nil || !shown {
		return "", errors.Join(ErrEnvironmentHidden, err)
	}
	return value, nil
}

// splitArguments returns the argv of a kern.procargs2 read, and what follows
// it.
func splitArguments(data []byte) (args []string, rest []byte) {
	if len(data) < 4 {
		return nil, nil
	}
	argc := int(*(*int32)(unsafe.Pointer(&data[0])))
	rest = data[4:]
	end := bytes.IndexByte(rest, 0)
	if end < 0 {
		return nil, nil
	}
	rest = rest[end:]
	// The executable path is padded with NULs up to argv[0].
	for len(rest) > 0 && rest[0] == 0 {
		rest = rest[1:]
	}
	for len(args) < argc && len(rest) > 0 {
		end := bytes.IndexByte(rest, 0)
		if end < 0 {
			end = len(rest)
		}
		args = append(args, string(rest[:end]))
		rest = rest[min(end+1, len(rest)):]
	}
	return args, rest
}

// kern.procargs2 starts with argc, followed by the executable path and then
// argv/environment. Unlike ps comm, that first path does not use argv[0].
func darwinExecutable(pid int) (string, error) {
	var path string
	err := procargs2(pid, func(data []byte) error {
		if len(data) <= 4 {
			return fmt.Errorf("missing executable for process %d", pid)
		}
		end := bytes.IndexByte(data[4:], 0)
		if end <= 0 {
			return fmt.Errorf("invalid executable for process %d", pid)
		}
		path = string(data[4 : 4+end])
		return nil
	})
	return path, err
}
