//go:build linux

package sessionctl

import (
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// PeerCredFromConn extracts the kernel-verified peer PID and UID using SO_PEERCRED.
func PeerCredFromConn(conn net.Conn) (PeerCred, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return PeerCred{}, errors.New("sessionctl: connection is not *net.UnixConn")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return PeerCred{}, fmt.Errorf("sessionctl: getting syscall conn: %w", err)
	}

	var cred PeerCred
	var sockErr error
	if ctrlErr := raw.Control(func(fd uintptr) {
		if fd > math.MaxInt {
			sockErr = errors.New("sessionctl: socket fd overflow")
			return
		}
		ucred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err != nil {
			sockErr = fmt.Errorf("sessionctl: SO_PEERCRED: %w", err)
			return
		}
		if ucred.Pid <= 0 {
			sockErr = fmt.Errorf("sessionctl: invalid peer pid %d", ucred.Pid)
			return
		}
		if uint64(ucred.Uid) > math.MaxInt {
			sockErr = errors.New("sessionctl: peer UID overflow")
			return
		}
		cred = PeerCred{
			PID: int(ucred.Pid),
			UID: int(ucred.Uid),
		}
	}); ctrlErr != nil {
		return PeerCred{}, fmt.Errorf("sessionctl: raw control: %w", ctrlErr)
	}
	if sockErr != nil {
		return PeerCred{}, sockErr
	}
	return cred, nil
}

// ParentPID returns the OS parent PID of pid by reading /proc/<pid>/stat.
func ParentPID(pid int) (int, error) {
	if pid <= 0 {
		return 0, fmt.Errorf("sessionctl: invalid pid %d", pid)
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	ppid, _, err := parseLinuxProcStat(string(raw))
	return ppid, err
}

// ProcessStartTime returns a process start value strictly > 1_000_000_000 derived
// from /proc/stat btime and /proc/<pid>/stat starttime ticks.
func ProcessStartTime(pid int) (int64, error) {
	if pid <= 0 {
		return 0, fmt.Errorf("sessionctl: invalid pid %d", pid)
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	_, ticks, err := parseLinuxProcStat(string(raw))
	if err != nil {
		return 0, err
	}
	if procStat, err := os.ReadFile("/proc/stat"); err == nil {
		if btime, ok := parseLinuxBootTime(string(procStat)); ok {
			return btime*1_000_000 + ticks, nil
		}
	}
	return ticks + 1_000_000_000, nil
}

// TTYName resolves the device path for an open TTY file descriptor via /proc/self/fd.
func TTYName(f *os.File) string {
	if f == nil {
		return ""
	}
	target, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
	if err != nil || !strings.HasPrefix(target, "/dev/") {
		return ""
	}
	return target
}
