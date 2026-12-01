package sessionctl

import (
	"maps"
	"slices"

	"github.com/jskswamy/aide/internal/session"
)

// BuildFallbackInspect constructs a secret-free baseline InspectResponse from
// a session.State when full config/capability resolution is unavailable.
func BuildFallbackInspect(
	st session.State,
	staged *session.ChangeSet,
	stagedHash string,
	gen, childPID int,
	hostState string,
	meta Meta,
	drift bool,
) InspectResponse {
	netMode := st.NetworkMode
	if netMode == "" {
		if st.UnrestrictedNetwork {
			netMode = "unrestricted"
		} else {
			netMode = "outbound"
		}
	}
	activeCaps := make([]CapabilitySummary, 0, len(st.WithCaps))
	for _, name := range st.WithCaps {
		activeCaps = append(activeCaps, CapabilitySummary{Name: name, Source: "--with"})
	}
	autoApprove := st.AutoApprove != nil && *st.AutoApprove
	if meta.SchemaVersion == 0 {
		meta = Meta{
			SchemaVersion:    SchemaVersion,
			AideSessionID:    st.AideSessionID,
			CWD:              st.CWD,
			ProjectRoot:      st.ProjectRoot,
			Profile:          st.Profile,
			Harness:          st.Harness,
			HarnessSessionID: st.HarnessSessionID,
		}
	}
	return InspectResponse{
		SchemaVersion: SchemaVersion,
		Meta:          meta,
		Generation:    gen,
		ChildPID:      childPID,
		HostState:     hostState,
		State:         st.Clone(),
		Staged:        staged,
		StagedHash:    stagedHash,
		Effective: InspectPolicy{
			Profile:        st.Profile,
			Harness:        st.Harness,
			Gateway:        st.Gateway,
			AutoApprove:    autoApprove,
			NetworkMode:    netMode,
			AllowPorts:     slices.Clone(st.AllowPorts),
			ActiveCaps:     activeCaps,
			DisabledCaps:   slices.Clone(st.WithoutCaps),
			Unguarded:      slices.Clone(st.Unguard),
			ReadablePaths:  slices.Clone(st.ExtraReadable),
			WritablePaths:  slices.Clone(st.ExtraWritable),
			DeniedPaths:    slices.Clone(st.ExtraDenied),
			EnvNames:       slices.Sorted(maps.Keys(st.SessionEnv)),
			SecretRefNames: slices.Sorted(maps.Keys(st.SessionSecretRefs)),
			ConfigDrift:    drift,
		},
		Available: InspectAvailable{
			DefaultHarnessSwitch: "transfer",
		},
	}
}
