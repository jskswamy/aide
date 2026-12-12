//go:build !darwin && !linux

package sessionhost

func ptyEchoEnabled(int) bool { return false }
