package launcher

import (
	"slices"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/envscrub"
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
// It creates nothing. err is set when the dir fails rtk.CheckProfileDir
// (the sandbox grant refuses the same dir), so the caller can say why
// the session has no rtk tracking.
func rtkSessionEnv(caps *capability.Set, profile string, profileEnv map[string]string, blocked []string, home, goos string) (dir string, env map[string]string, err error) {
	if !rtkActive(caps) {
		return "", nil, nil
	}
	dir = rtk.ProfileDir(home, goos, profile)
	if dir == "" {
		return "", nil, nil
	}
	if err := rtk.CheckProfileDir(home, goos, dir); err != nil {
		return "", nil, err
	}
	env = rtk.SessionEnv(dir)
	for k := range env {
		if _, set := profileEnv[k]; set || envscrub.MatchAnyEnvPattern(blocked, k) {
			delete(env, k)
		}
	}
	if len(env) == 0 {
		return "", nil, nil // nothing points rtk at the dir, so do not create it
	}
	return dir, env, nil
}
