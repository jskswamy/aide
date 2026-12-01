//go:build !darwin && !linux

package sessionctl

import (
	"errors"
	"net"
	"os"
)

// PeerCredFromConn is unsupported on non-Darwin/non-Linux platforms and fails closed.
func PeerCredFromConn(_ net.Conn) (PeerCred, error) {
	return PeerCred{}, errors.New("sessionctl: peer credentials unsupported on this OS")
}

// ParentPID is unsupported on non-Darwin/non-Linux platforms.
func ParentPID(_ int) (int, error) {
	return 0, errors.New("sessionctl: ParentPID unsupported on this OS")
}

// ProcessStartTime is unsupported on non-Darwin/non-Linux platforms.
func ProcessStartTime(_ int) (int64, error) {
	return 0, errors.New("sessionctl: ProcessStartTime unsupported on this OS")
}

// TTYName returns an empty string on unsupported platforms.
func TTYName(_ *os.File) string {
	return ""
}
