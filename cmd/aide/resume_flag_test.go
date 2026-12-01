package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/launcher"
)

func TestResumeFlagParsing(t *testing.T) {
	tests := []struct {
		name          string
		cliArgs       []string
		wantResumeSet bool
		wantResume    string
		wantArgs      []string
		wantWithCaps  []string
	}{
		{
			name:          "no resume flag",
			cliArgs:       []string{"--", "--model", "opus"},
			wantResumeSet: false,
			wantResume:    "",
			wantArgs:      []string{"--model", "opus"},
		},
		{
			name:          "bare --resume",
			cliArgs:       []string{"--resume"},
			wantResumeSet: true,
			wantResume:    "latest",
			wantArgs:      nil,
		},
		{
			name:          "--resume=uuid",
			cliArgs:       []string{"--resume=550e8400-e29b-41d4-a716-446655440000"},
			wantResumeSet: true,
			wantResume:    "550e8400-e29b-41d4-a716-446655440000",
			wantArgs:      nil,
		},
		{
			name:          "space separated --resume uuid",
			cliArgs:       []string{"--resume", "550e8400-e29b-41d4-a716-446655440000"},
			wantResumeSet: true,
			wantResume:    "550e8400-e29b-41d4-a716-446655440000",
			wantArgs:      nil,
		},
		{
			name:          "space separated --resume uuid with --with",
			cliArgs:       []string{"--resume", "550e8400-e29b-41d4-a716-446655440000", "--with", "k8s"},
			wantResumeSet: true,
			wantResume:    "550e8400-e29b-41d4-a716-446655440000",
			wantArgs:      nil,
			wantWithCaps:  []string{"k8s"},
		},
		{
			name:          "bare --resume followed by -- and agent flags",
			cliArgs:       []string{"--resume", "--", "--model", "opus"},
			wantResumeSet: true,
			wantResume:    "latest",
			wantArgs:      []string{"--model", "opus"},
		},
		{
			name:          "space separated --resume uuid followed by -- and agent flags",
			cliArgs:       []string{"--resume", "sess-123", "--", "--model", "opus"},
			wantResumeSet: true,
			wantResume:    "sess-123",
			wantArgs:      []string{"--model", "opus"},
		},
		{
			name:          "bare --resume with multi-word prompt left in args",
			cliArgs:       []string{"--resume", "fix the tests"},
			wantResumeSet: true,
			wantResume:    "latest",
			wantArgs:      []string{"fix the tests"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotLauncher *launcher.Launcher
			var gotArgs, gotWith []string
			cmd := buildRootCmd(func(l *launcher.Launcher, _ string, _ string, args []string, _, _ bool, withCaps, _ []string) error {
				gotLauncher = l
				gotArgs = args
				gotWith = withCaps
				return nil
			})
			cmd.SetArgs(tc.cliArgs)
			if err := cmd.Execute(); err != nil {
				t.Fatalf("Execute(%v) error = %v", tc.cliArgs, err)
			}
			if gotLauncher == nil {
				t.Fatal("launchRunner was not called")
			}
			if gotLauncher.ResumeSet != tc.wantResumeSet {
				t.Errorf("ResumeSet = %v, want %v", gotLauncher.ResumeSet, tc.wantResumeSet)
			}
			if gotLauncher.Resume != tc.wantResume {
				t.Errorf("Resume = %q, want %q", gotLauncher.Resume, tc.wantResume)
			}
			if !slices.Equal(gotArgs, tc.wantArgs) {
				t.Errorf("args = %v, want %v", gotArgs, tc.wantArgs)
			}
			if !slices.Equal(gotWith, tc.wantWithCaps) {
				t.Errorf("withCaps = %v, want %v", gotWith, tc.wantWithCaps)
			}
		})
	}

	// Unknown subcommand without --resume must still fail.
	cmd := buildRootCmd(func(*launcher.Launcher, string, string, []string, bool, bool, []string, []string) error {
		t.Fatal("launchRunner should not be called for unknown command")
		return nil
	})
	cmd.SetArgs([]string{"boguscmd"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("expected unknown command error, got %v", err)
	}
}
