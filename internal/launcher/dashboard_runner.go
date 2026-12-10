package launcher

import (
	"context"
	"os"

	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/sessionhost"
	"github.com/jskswamy/aide/internal/tui/dashboard"
)

func (r *launcherModalRunner) runDefaultDashboard(ctx context.Context, req sessionhost.ModalRequest) error {
	home := req.HomeDir
	if home == "" {
		home = r.homeDir
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}

	return dashboard.Run(ctx, dashboard.Config{
		ConfigDir:    r.launcher.configDir(),
		StateDir:     req.StateDir,
		CWD:          r.cwd,
		ProjectRoot:  r.projectRoot,
		HomeDir:      home,
		Version:      r.launcher.Version,
		Cols:           req.Cols,
		Rows:           req.Rows,
		InitialRoute:   dashboard.RouteProfileOverview,
		OpenSetupModal: false,
		Embedded:       true,
		UseAltScreen:   false,
		Input:        req.Input,
		Output:       req.Output,
		ResizeCh:     req.ResizeCh,
		ProfileHint:  req.SessionState.Profile,
		Deps: dashboard.Deps{
			LoadDoctor: r.loadDoctorForDashboard,
		},
	})
}

// LoadDoctorReport evaluates config-wide and directory-scoped doctor checks
// for cwd, configDir, and homeDir without prompting or decrypting secrets.
func (l *Launcher) LoadDoctorReport(cwd, configDir, homeDir string) (doctor.Report, error) {
	return EvaluateDoctor(DoctorOptions{
		Version:   l.Version,
		CWD:       cwd,
		HomeDir:   homeDir,
		ConfigDir: configDir,
		Profile:   l.Profile,
		Inputs: SelectionInputs{
			Credentials:    l.Credentials,
			CredentialsSet: l.CredentialsSet,
			Auth:           l.Auth,
		},
		LookPath:   l.LookPath,
		TrustStore: l.TrustStore,
	}), nil
}

func (r *launcherModalRunner) loadDoctorForDashboard(_ context.Context, cwd, configDir, homeDir string) (doctor.Report, error) {
	return r.launcher.LoadDoctorReport(cwd, configDir, homeDir)
}
