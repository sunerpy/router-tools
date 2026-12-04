package app_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sunerpy/router-tools/internal/app"
	"github.com/sunerpy/router-tools/internal/backup"
	"github.com/sunerpy/router-tools/internal/device"
	"github.com/sunerpy/router-tools/internal/secret"
)

// writeSchemaTwoBackupAt writes a schema-2 backup: one raw partition read, one UBI volume recorded. With
// unreadRaw the raw partition is recorded as unread too, which spec §14.6 forbids.
func writeSchemaTwoBackupAt(t *testing.T, directory string, identity backup.DeviceIdentity, unreadRaw bool) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(directory, "partitions"), 0o700); err != nil {
		t.Fatal(err)
	}
	mtdText := "dev: size erasesize name\nmtd0: 00000004 00020000 \"boot\"\nmtd1: 00000004 00020000 \"crash\"\nmtd2: 00000003 0001f000 \"cfg\"\n"
	files := map[string][]byte{
		"mtd.txt":                    []byte(mtdText),
		"partitions/mtd00_boot.bin":  {0, 1, 2, 3},
		"partitions/mtd01_crash.bin": {4, 5, 6, 7},
	}
	raw := func(index int, name, file string) backup.Partition {
		return backup.Partition{
			Index: index, Name: name, Size: 4, EraseSize: 0x20000, Type: "nand",
			Source: fmt.Sprintf("/dev/mtd%d", index), File: file, SHA256: fmt.Sprintf("%x", sha256.Sum256(files[file])),
		}
	}
	crash := raw(1, "crash", "partitions/mtd01_crash.bin")
	if unreadRaw {
		delete(files, crash.File)
		crash = backup.Partition{Index: 1, Name: "crash", Size: 4, EraseSize: 0x20000, Type: "nand", NotRead: "ubi_volume"}
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(directory, filepath.FromSlash(name)), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	manifest := backup.Manifest{
		SchemaVersion: 2, ToolVersion: "test", CreatedAt: time.Now().UTC(), Complete: true, Device: identity,
		BootID: "00000000-0000-0000-0000-000000000001", MTDTextFile: "mtd.txt",
		Partitions: []backup.Partition{
			raw(0, "boot", "partitions/mtd00_boot.bin"), crash,
			{Index: 2, Name: "cfg", Size: 3, EraseSize: 0x1f000, Type: "ubi", NotRead: "ubi_volume"},
		},
	}
	manifestData, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(directory, "manifest.json"), manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	files["manifest.json"] = manifestData
	var paths []string
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	var sums strings.Builder
	for _, path := range paths {
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(files[path]), path)
	}
	if err := os.WriteFile(filepath.Join(directory, "SHA256SUMS"), []byte(sums.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A schema-2 managed backup counts as the router's backup, so the guided run skips its backup step.
func TestGuidePlanAcceptsASchemaTwoManagedBackup(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	target := device.DefaultTarget()
	identity := backup.DeviceIdentity{DeviceID: "DEVICE", Hardware: "R1", ROMVersion: "1.0", Profile: "acme-r1-1.0"}
	writeSchemaTwoBackupAt(t, filepath.Join(root, "acme-r1", "192.168.31.1-"+device.RecoveryKey(target)[:12], "20261204T010000Z"), identity, false)
	service := managedService(t, newAllOps(), app.Options{BackupRoot: root})
	plan, err := service.GuidePlan(t.Context(), app.GuideRequest{Target: target, Goals: []string{app.GoalSSH, app.GoalBackup}}, nil)
	if err != nil {
		t.Fatalf("GuidePlan() error = %v", err)
	}
	if plan.Steps[1].ID != app.StepBackup || plan.Steps[1].Action != app.ActionSkip {
		t.Fatalf("backup step = %+v, want skip", plan.Steps[1])
	}
}

// Deep persistence accepts a schema-2 backup, and refuses one that left a raw partition unread before the lock,
// the journal and the adapter.
func TestDeepChecksSchemaTwoBackupsBeforeTheLock(t *testing.T) {
	t.Parallel()

	const profileID = "xiaomi-rd08-1.1.96"
	identity := backup.DeviceIdentity{DeviceID: "DEVICE", Hardware: "RD08", ROMVersion: "1.1.96", Profile: profileID}
	for name, tc := range map[string]struct {
		unreadRaw bool
		code      string
	}{
		"valid schema 2":       {code: device.CodeDeepJournalExists},
		"raw partition unread": {unreadRaw: true, code: device.CodeBackupIncomplete},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			backupDir := t.TempDir()
			writeSchemaTwoBackupAt(t, backupDir, identity, tc.unreadRaw)
			driver := fakeDriver{profile: device.Profile{ID: profileID, Capabilities: []device.Capability{device.CapabilityDeepPersist}, Deep: rd08Deep}, match: device.MatchResult{Level: device.ExactMatch}}
			prober := &deepAppProber{fakeProber: fakeProber{result: device.ProbeResult{Observation: device.Observation{DeviceID: "DEVICE", Hardware: "RD08", ROMVersion: "1.1.96"}}}}
			service, _ := app.NewService(newTestRegistry(t, driver, prober), prober)
			password, _ := secret.NewPassword("root")
			runDir := t.TempDir()
			// An existing journal stops a run that passed the backup checks, before the adapter.
			journalPath := filepath.Join(runDir, "192.168.31.1-deep.json")
			if err := os.WriteFile(journalPath, []byte("unfinished"), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := service.DeepPersist(t.Context(), app.DeepRequest{
				Target: device.DefaultTarget(), RootPassword: password, AllowTelnet: true,
				AckDeep: "RD08-DEEP", BackupDir: backupDir, RunDir: runDir,
			}, nil)
			assertCode(t, err, tc.code)
			if prober.calls != 0 {
				t.Fatalf("deep adapter ran %d times", prober.calls)
			}
		})
	}
}
