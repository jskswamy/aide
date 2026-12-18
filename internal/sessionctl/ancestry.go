package sessionctl

import (
	"errors"
	"strconv"
	"strings"
	"syscall"
)

// PeerCred holds the kernel-verified peer process and user IDs of a Unix socket connection.
type PeerCred struct {
	PID int
	UID int
}

// IsProcessAlive reports whether pid refers to a currently running process.
func IsProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// IsSelfOrDescendant reports whether peerPID equals aidePID or has aidePID
// anywhere in its OS parent-PID ancestry chain. It fails closed (returns true)
// on invalid PIDs, lookup errors, PPID cycles/self-loops, or depth exhaustion.
func IsSelfOrDescendant(peerPID, aidePID int, parentLookup func(int) (int, error)) bool {
	return hasAncestorOrSelf(peerPID, aidePID, 1024, true, parentLookup)
}

// IsDescendantOrSelf is the allow-polarity counterpart to IsSelfOrDescendant
// for authorizing connections to a private helper socket (e.g. <scratch>/s).
// It returns true ONLY when peerPID equals rootPID or has rootPID verified in
// its OS parent-PID chain within 64 hops, failing closed (false) on invalid
// PIDs, lookup errors, cycles, or depth exhaustion.
func IsDescendantOrSelf(peerPID, rootPID int, parentLookup func(int) (int, error)) bool {
	return hasAncestorOrSelf(peerPID, rootPID, 64, false, parentLookup)
}

func hasAncestorOrSelf(peerPID, targetPID, maxDepth int, failClosed bool, parentLookup func(int) (int, error)) bool {
	if peerPID <= 0 || targetPID <= 0 {
		return failClosed
	}
	if peerPID == targetPID {
		return true
	}
	if parentLookup == nil {
		parentLookup = ParentPID
	}

	visited := make(map[int]bool, 16)
	cur := peerPID
	for range maxDepth {
		if visited[cur] {
			return failClosed
		}
		visited[cur] = true

		ppid, err := parentLookup(cur)
		if err != nil {
			return failClosed
		}
		if ppid == targetPID {
			return true
		}
		if ppid <= 1 {
			return false
		}
		if ppid == cur {
			return failClosed
		}
		cur = ppid
	}
	return failClosed
}

func parseLinuxProcStat(stat string) (ppid int, startTicks int64, err error) {
	idx := strings.LastIndexByte(stat, ')')
	if idx < 0 || idx+1 >= len(stat) {
		return 0, 0, errors.New("sessionctl: malformed /proc stat line")
	}
	fields := strings.Fields(stat[idx+1:])
	// After ") ", field 0 is state, field 1 is ppid (4th overall), field 19 is starttime (22nd overall).
	if len(fields) <= 19 {
		return 0, 0, errors.New("sessionctl: truncated /proc stat fields")
	}
	ppid, err = strconv.Atoi(fields[1])
	if err != nil {
		return 0, 0, err
	}
	startTicks, err = strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		return 0, 0, err
	}
	return ppid, startTicks, nil
}

func parseLinuxBootTime(procStat string) (int64, bool) {
	for _, line := range strings.Split(procStat, "\n") {
		if strings.HasPrefix(line, "btime ") {
			valStr := strings.TrimSpace(strings.TrimPrefix(line, "btime "))
			btime, err := strconv.ParseInt(valStr, 10, 64)
			if err == nil && btime > 0 {
				return btime, true
			}
		}
	}
	return 0, false
}
