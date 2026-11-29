package launcher

import (
	"slices"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/rtk"
)

// rtkActive reports whether the rtk capability, or one extending it, is
// in caps. Launch and the statusline preview both decide with it.
func rtkActive(caps *capability.Set) bool {
	if caps == nil {
		return false
	}
	return slices.ContainsFunc(caps.Capabilities, func(c capability.ResolvedCapability) bool {
		return c.Name == "rtk" || slices.Contains(c.Sources, "rtk")
	})
}

// rtkSessionEnv is the profile's rtk dir and the env that points rtk at
// it, minus keys the profile's own env sets or never_allow_env blocks.
// It creates nothing.
func rtkSessionEnv(caps *capability.Set, profile string, profileEnv map[string]string, blocked []string, home, goos string) (string, map[string]string) {
	if !rtkActive(caps) {
		return "", nil
	}
	dir := rtk.ProfileDir(home, goos, profile)
	if dir == "" || rtk.CheckProfileDir(home, goos, dir) != nil {
		return "", nil // the sandbox grant refuses the same dir
	}
	env := rtk.SessionEnv(dir)
	for k := range env {
		if _, set := profileEnv[k]; set || slices.Contains(blocked, k) {
			delete(env, k)
		}
	}
	if len(env) == 0 {
		return "", nil // nothing points rtk at the dir, so do not create it
	}
	return dir, env
}
