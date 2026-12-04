package app_test

import (
	"testing"

	"github.com/sunerpy/router-tools/internal/app"
	"github.com/sunerpy/router-tools/internal/device"
	"github.com/sunerpy/router-tools/internal/safety/hostkey"
	"github.com/sunerpy/router-tools/internal/secret"
)

// Spec §9.3 item 7: a changed key during deep persistence stops the run for a person to check; nobody is asked
// to replace it in the middle of the reboots. Unknown keys keep their confirmation.
func TestDeepNeverOffersToReplaceAChangedHostKey(t *testing.T) {
	t.Parallel()

	const profileID = "xiaomi-rd08-1.1.96"
	backupDir := makeDeepBackupFixture(t, profileID)
	driver := fakeDriver{profile: device.Profile{ID: profileID, Capabilities: []device.Capability{device.CapabilityDeepPersist}, Deep: rd08Deep}, match: device.MatchResult{Level: device.ExactMatch}}
	prober := &deepAppProber{
		fakeProber: fakeProber{result: device.ProbeResult{Observation: device.Observation{DeviceID: "DEVICE", Hardware: "RD08", ROMVersion: "1.1.96"}}},
		result:     app.DeepResult{Status: app.StatusSucceeded, FinalSSHVerified: true, SoftVerified: true},
	}
	service, _ := app.NewService(newTestRegistry(t, driver, prober), prober)
	password, _ := secret.NewPassword("root")
	confirm := func(hostkey.Prompt) bool { return true }
	_, _ = service.DeepPersist(t.Context(), app.DeepRequest{
		Target: device.DefaultTarget(), RootPassword: password, AllowTelnet: true,
		AckDeep: "RD08-DEEP", BackupDir: backupDir, RunDir: t.TempDir(),
		HostKeyPolicy: hostkey.Policy{KnownHostsPath: "known_hosts", Confirm: confirm, ConfirmChange: confirm},
	}, nil)
	if prober.calls != 1 {
		t.Fatalf("adapter calls = %d", prober.calls)
	}
	if policy := prober.params.HostKeyPolicy; policy.ConfirmChange != nil || policy.Confirm == nil {
		t.Fatalf("deep adapter policy: change confirmation set = %t, unknown-key confirmation set = %t", policy.ConfirmChange != nil, policy.Confirm != nil)
	}
}
