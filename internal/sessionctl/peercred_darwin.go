//go:build darwin

package sessionctl

import (
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// PeerCredFromConn extracts the kernel-verified peer PID and UID from a Unix domain socket connection.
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
		ifd := int(fd)
		pid, err := unix.GetsockoptInt(ifd, unix.SOL_LOCAL, unix.LOCAL_PEERPID)
		if err != nil {
			sockErr = fmt.Errorf("sessionctl: LOCAL_PEERPID: %w", err)
			return
		}
		xu, err := unix.GetsockoptXucred(ifd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		if err != nil {
			sockErr = fmt.Errorf("sessionctl: LOCAL_PEERCRED: %w", err)
			return
		}
		if uint64(xu.Uid) > math.MaxInt {
			sockErr = errors.New("sessionctl: peer UID overflow")
			return
		}
		cred = PeerCred{
			PID: pid,
			UID: int(xu.Uid),
		}
	}); ctrlErr != nil {
		return PeerCred{}, fmt.Errorf("sessionctl: raw control: %w", ctrlErr)
	}
	if sockErr != nil {
		return PeerCred{}, sockErr
	}
	return cred, nil
}

// ParentPID returns the OS parent PID of pid using kern.proc.pid.
func ParentPID(pid int) (int, error) {
	if pid <= 0 {
		return 0, fmt.Errorf("sessionctl: invalid pid %d", pid)
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0, fmt.Errorf("sessionctl: sysctl kern.proc.pid(%d): %w", pid, err)
	}
	return int(kp.Eproc.Ppid), nil
}

// ProcessStartTime returns the process start timestamp in microseconds since epoch (> 1_000_000_000).
func ProcessStartTime(pid int) (int64, error) {
	if pid <= 0 {
		return 0, fmt.Errorf("sessionctl: invalid pid %d", pid)
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0, fmt.Errorf("sessionctl: sysctl kern.proc.pid(%d): %w", pid, err)
	}
	sec := int64(kp.Proc.P_starttime.Sec)
	usec := int64(kp.Proc.P_starttime.Usec)
	start := sec*1_000_000 + usec
	if start <= 1_000_000_000 {
		start += 1_000_000_000
	}
	return start, nil
}

// TTYName resolves the device path for an open TTY file descriptor without unsafe.
func TTYName(f *os.File) string {
	if f == nil {
		return ""
	}
	fd := f.Fd()
	if fd > math.MaxInt {
		return ""
	}
	var st unix.Stat_t
	if err := unix.Fstat(int(fd), &st); err != nil {
		return ""
	}
	if (st.Mode & unix.S_IFMT) != unix.S_IFCHR {
		return ""
	}
	if st.Rdev < 0 {
		return ""
	}
	rdev := uint64(st.Rdev)
	minor := unix.Minor(rdev)
	candidate := fmt.Sprintf("/dev/ttys%03d", minor)
	if matchesCharRdev(candidate, rdev) {
		return candidate
	}
	for _, pat := range []string{"/dev/ttys*", "/dev/tty*"} {
		matches, err := filepath.Glob(pat)
		if err != nil {
			continue
		}
		for _, m := range matches {
			if matchesCharRdev(m, rdev) {
				return m
			}
		}
	}
	return ""
}

func matchesCharRdev(path string, rdev uint64) bool {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return false
	}
	return (st.Mode&unix.S_IFMT) == unix.S_IFCHR && st.Rdev >= 0 && uint64(st.Rdev) == rdev
}
