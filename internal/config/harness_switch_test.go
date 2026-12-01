package config

import "testing"

func TestPreferences_HarnessSwitchValidationAndResolution(t *testing.T) {
	if err := (&Preferences{HarnessSwitch: HarnessSwitchTransfer}).Validate(); err != nil {
		t.Fatalf("transfer should be valid: %v", err)
	}
	if err := (&Preferences{HarnessSwitch: HarnessSwitchFresh}).Validate(); err != nil {
		t.Fatalf("fresh should be valid: %v", err)
	}
	if err := (&Preferences{HarnessSwitch: "bogus"}).Validate(); err == nil {
		t.Fatal("expected error for invalid harness_switch")
	}

	// Default when unset is "transfer".
	def := ResolvePreferences(nil, nil)
	if def.HarnessSwitch != HarnessSwitchTransfer {
		t.Fatalf("default HarnessSwitch = %q, want %q", def.HarnessSwitch, HarnessSwitchTransfer)
	}

	// Global "fresh" survives ResolvePreferences.
	glob := &Preferences{HarnessSwitch: HarnessSwitchFresh}
	resGlob := ResolvePreferences(glob, nil)
	if resGlob.HarnessSwitch != HarnessSwitchFresh {
		t.Fatalf("global HarnessSwitch = %q, want %q", resGlob.HarnessSwitch, HarnessSwitchFresh)
	}

	// Project layer overrides global.
	proj := &Preferences{HarnessSwitch: HarnessSwitchTransfer}
	resProj := ResolvePreferences(glob, proj)
	if resProj.HarnessSwitch != HarnessSwitchTransfer {
		t.Fatalf("project override HarnessSwitch = %q, want %q", resProj.HarnessSwitch, HarnessSwitchTransfer)
	}

	merged := mergePreferences(glob, &Preferences{})
	if merged == nil || merged.HarnessSwitch != HarnessSwitchFresh {
		t.Fatalf("mergePreferences dropped HarnessSwitch: %+v", merged)
	}
}
