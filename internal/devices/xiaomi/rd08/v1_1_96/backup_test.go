package rd08v1196

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunerpy/router-tools/internal/backup"
	"github.com/sunerpy/router-tools/internal/device"
	"github.com/sunerpy/router-tools/internal/safety/hostkey"
	"github.com/sunerpy/router-tools/internal/secret"
	"github.com/sunerpy/router-tools/internal/transport/shell"
)

// rd08BackupShell is a root SSH shell with the RD08 1.1.96 shape: raw NAND partitions and gluebi UBI volumes.
type rd08BackupShell struct {
	rootFakeShell
	commands []string
}

func (s *rd08BackupShell) Run(ctx context.Context, command string, options shell.RunOptions) (shell.CommandResult, error) {
	s.commands = append(s.commands, command)
	switch command {
	case "cat /proc/mtd":
		return shell.CommandResult{Started: true, Stdout: []byte("dev:    size   erasesize  name\n" +
			"mtd0: 00000004 00020000 \"0:SBL1\"\nmtd1: 00000003 0001f000 \"cfg\"\n")}, nil
	case "cat /sys/class/mtd/mtd0/type":
		return shell.CommandResult{Started: true, Stdout: []byte("nand\n")}, nil
	case "cat /sys/class/mtd/mtd1/type":
		return shell.CommandResult{Started: true, Stdout: []byte("ubi\n")}, nil
	case "test -r /dev/mtd0":
		return shell.CommandResult{Started: true}, nil
	}
	return s.rootFakeShell.Run(ctx, command, options)
}

func (s *rd08BackupShell) Stream(_ context.Context, command string, destination io.Writer, _ int64) (shell.CommandResult, error) {
	s.commands = append(s.commands, command)
	if command != "cat /dev/mtd0" {
		result := shell.CommandResult{Started: true, ExitCode: 1, Stderr: []byte("cat: can't open: Resource busy\n")}
		return result, &shell.RemoteCommandError{Result: result}
	}
	_, _ = destination.Write([]byte{1, 2, 3, 4})
	return shell.CommandResult{Started: true}, nil
}

// RD08 1.1.96 reads its raw NAND partitions and records the UBI volumes (spec §14.1), so a backup of a router
// whose /data volume is mounted completes.
func TestCreateBackupRecordsUBIVolumes(t *testing.T) {
	t.Parallel()

	remote := &rd08BackupShell{rootFakeShell: rootFakeShell{uid: "0\n", bootID: "00000000-0000-0000-0000-000000000001\n"}}
	prober := NewProber(nil)
	prober.sshDial = func(context.Context, device.Target, secret.Password, hostkey.Policy) (shell.Shell, error) {
		return remote, nil
	}
	password, _ := secret.NewPassword("root-pass")
	manifest, err := prober.CreateBackup(t.Context(), device.DefaultTarget(), password, hostkey.Policy{}, backup.CreateOptions{
		OutputDir: filepath.Join(t.TempDir(), "backup"), ToolVersion: "test",
		Device:    backup.DeviceIdentity{DeviceID: "DEVICE", Hardware: "RD08", ROMVersion: "1.1.96", Profile: "xiaomi-rd08-1.1.96"},
		Now:       func() time.Time { return time.Unix(1700000000, 0).UTC() },
		FreeSpace: func(string) (uint64, error) { return 1 << 20, nil },
	})
	if err != nil {
		t.Fatalf("CreateBackup() error = %v; commands = %q", err, remote.commands)
	}
	if manifest.SchemaVersion != 2 || len(manifest.Partitions) != 2 || manifest.Partitions[1].NotRead != "ubi_volume" {
		t.Fatalf("manifest = %+v", manifest)
	}
	for _, command := range remote.commands {
		if strings.Contains(command, "mtd1") && !strings.HasPrefix(command, "cat /sys/class/mtd/") {
			t.Fatalf("the UBI volume device was touched: %q", command)
		}
	}
}
