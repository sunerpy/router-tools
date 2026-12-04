package backup_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sunerpy/router-tools/internal/backup"
	"github.com/sunerpy/router-tools/internal/device"
	"github.com/sunerpy/router-tools/internal/transport/shell"
)

// rd08LikeMTD mirrors the RD08 1.1.96 layout in miniature: raw NAND partitions (erase size 0x20000) followed by
// UBI volumes that gluebi exposes as MTD devices (erase size 0x1f000, the LEB size).
const rd08LikeMTD = "dev:    size   erasesize  name\n" +
	"mtd0: 00000004 00020000 \"0:SBL1\"\n" +
	"mtd1: 00000002 00020000 \"crash\"\n" +
	"mtd2: 00000003 0001f000 \"kernel\"\n" +
	"mtd3: 00000005 0001f000 \"cfg\"\n"

var rd08Policy = backup.LayoutPolicy{ReadTypes: []string{"nand"}, RecordUBIVolumes: true}

// layoutShell answers the fixed backup commands, the sysfs type reads, and injected failures.
type layoutShell struct {
	mtdText string
	types   map[int]string // missing index: the type read exits 1
	typeErr map[int]error
	data    map[string][]byte
	// streamErrs fails the next streams of a node, one error per attempt.
	streamErrs map[string][]error
	testErr    map[string]error
	// cancel is called while the stream of cancelNode runs, which then fails like the SSH stream does.
	cancel     context.CancelFunc
	cancelNode string
	commands   []string
}

func (s *layoutShell) Run(_ context.Context, command string, _ shell.RunOptions) (shell.CommandResult, error) {
	s.commands = append(s.commands, command)
	exit1 := func() (shell.CommandResult, error) {
		result := shell.CommandResult{Started: true, ExitCode: 1}
		return result, &shell.RemoteCommandError{Result: result}
	}
	switch {
	case command == "cat /proc/mtd":
		return shell.CommandResult{Stdout: []byte(s.mtdText), Started: true}, nil
	case strings.HasPrefix(command, "cat /sys/class/mtd/mtd") && strings.HasSuffix(command, "/type"):
		index, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(command, "cat /sys/class/mtd/mtd"), "/type"))
		if err != nil {
			return exit1()
		}
		if err := s.typeErr[index]; err != nil {
			return shell.CommandResult{}, err
		}
		value, ok := s.types[index]
		if !ok {
			return exit1()
		}
		return shell.CommandResult{Stdout: []byte(value + "\n"), Started: true}, nil
	case strings.HasPrefix(command, "test -r "):
		node := strings.TrimPrefix(command, "test -r ")
		if err := s.testErr[node]; err != nil {
			return shell.CommandResult{}, err
		}
		if _, ok := s.data[node]; ok {
			return shell.CommandResult{Started: true}, nil
		}
		return exit1()
	}
	return exit1()
}

func (s *layoutShell) Close() error { return nil }

func (s *layoutShell) Stream(ctx context.Context, command string, destination io.Writer, _ int64) (shell.CommandResult, error) {
	s.commands = append(s.commands, command)
	node := strings.TrimPrefix(command, "cat ")
	if s.cancel != nil && node == s.cancelNode {
		s.cancel()
		return shell.CommandResult{Started: true}, device.WrapError(device.CodeRemoteResultUnknown, "SSH stream result is unknown", ctx.Err())
	}
	if errs := s.streamErrs[node]; len(errs) > 0 {
		s.streamErrs[node] = errs[1:]
		var remoteErr *shell.RemoteCommandError
		if errors.As(errs[0], &remoteErr) {
			return remoteErr.Result, errs[0]
		}
		return shell.CommandResult{Started: true}, errs[0]
	}
	_, _ = destination.Write(s.data[node])
	return shell.CommandResult{Started: true}, nil
}

func newLayoutShell() *layoutShell {
	return &layoutShell{
		mtdText: rd08LikeMTD,
		types:   map[int]string{0: "nand", 1: "nand", 2: "ubi", 3: "ubi"},
		data: map[string][]byte{
			"/dev/mtd0": {0, 255, 1, 2},
			"/dev/mtd1": {3, 4},
			"/dev/mtd2": {9, 9, 9},
			"/dev/mtd3": {8, 8, 8, 8, 8},
		},
	}
}

func layoutOptions(t *testing.T, policy backup.LayoutPolicy, free uint64) backup.CreateOptions {
	t.Helper()
	return backup.CreateOptions{
		OutputDir:   filepath.Join(t.TempDir(), "new-backup"),
		ToolVersion: "test",
		Device:      backup.DeviceIdentity{DeviceID: "DEVICE", Hardware: "RD08", ROMVersion: "1.1.96", Profile: "xiaomi-rd08-1.1.96"},
		BootID:      "00000000-0000-0000-0000-000000000001",
		Now:         func() time.Time { return time.Unix(1700000000, 0).UTC() },
		FreeSpace:   func(string) (uint64, error) { return free, nil },
		Layout:      policy,
	}
}

func remoteFailure(exitCode int, stderr string) error {
	return &shell.RemoteCommandError{Result: shell.CommandResult{Started: true, ExitCode: exitCode, Stderr: []byte(stderr)}}
}

func commandsTouching(commands []string, nodes ...string) []string {
	var matched []string
	for _, command := range commands {
		for _, node := range nodes {
			if strings.HasSuffix(command, " "+node) {
				matched = append(matched, command)
			}
		}
	}
	return matched
}

// Spec §14.1: UBI volumes that gluebi exposes as MTD devices are recorded, never opened, because their bytes are
// inside the raw partitions the backup reads, and opening the device of a mounted UBIFS volume fails with EBUSY.
func TestCreateRecordsUBIVolumesWithoutReadingThem(t *testing.T) {
	t.Parallel()

	remote := newLayoutShell()
	// Exactly the read entries (6 bytes) plus the 10% margin (0): counting the volumes would need 15 bytes.
	options := layoutOptions(t, rd08Policy, 6)
	manifest, err := backup.Create(t.Context(), remote, options)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if touched := commandsTouching(remote.commands, "/dev/mtd2", "/dev/mtd3", "/dev/mtdblock2", "/dev/mtdblock3"); len(touched) != 0 {
		t.Fatalf("UBI volume devices were checked or read: %q", touched)
	}
	firstRead := -1
	types := 0
	for index, command := range remote.commands {
		if strings.HasPrefix(command, "cat /sys/class/mtd/") {
			types++
			if firstRead >= 0 {
				t.Fatalf("type read %q after the first partition check (%q)", command, remote.commands[firstRead])
			}
		}
		if firstRead < 0 && strings.HasPrefix(command, "test -r ") {
			firstRead = index
		}
	}
	if types != 4 {
		t.Fatalf("type reads = %d, want one per MTD device; commands = %q", types, remote.commands)
	}
	if manifest.SchemaVersion != 2 || len(manifest.Partitions) != 4 {
		t.Fatalf("manifest = %+v", manifest)
	}
	for _, partition := range manifest.Partitions {
		switch partition.Index {
		case 0, 1:
			if partition.Type != "nand" || partition.NotRead != "" || partition.File == "" || partition.SHA256 == "" || partition.Source == "" {
				t.Fatalf("raw partition record = %+v", partition)
			}
		default:
			if partition.Type != "ubi" || partition.NotRead != "ubi_volume" || partition.File != "" || partition.SHA256 != "" || partition.Source != "" {
				t.Fatalf("UBI volume record = %+v", partition)
			}
		}
	}
	var stored map[string]any
	if err := json.Unmarshal(readFileFixture(t, filepath.Join(options.OutputDir, "manifest.json")), &stored); err != nil {
		t.Fatal(err)
	}
	volume := stored["partitions"].([]any)[3].(map[string]any)
	if _, has := volume["file"]; has || volume["not_read"] != "ubi_volume" || volume["type"] != "ubi" {
		t.Fatalf("stored UBI entry = %v", volume)
	}
	sums := string(readFileFixture(t, filepath.Join(options.OutputDir, "SHA256SUMS")))
	if lines := strings.Split(strings.TrimSpace(sums), "\n"); len(lines) != 4 || strings.Contains(sums, "mtd02") || strings.Contains(sums, "mtd03") {
		t.Fatalf("SHA256SUMS = %q, want mtd.txt, manifest.json and the two read files", sums)
	}
	if err := backup.Verify(options.OutputDir); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

// Without a layout policy (every profile but RD08 1.1.96) nothing changes: no sysfs reads, schema 1, and no new
// manifest keys.
func TestCreateWithoutLayoutPolicyKeepsSchemaOne(t *testing.T) {
	t.Parallel()

	remote := newLayoutShell()
	options := layoutOptions(t, backup.LayoutPolicy{}, 1<<20)
	manifest, err := backup.Create(t.Context(), remote, options)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	for _, command := range remote.commands {
		if strings.Contains(command, "/sys/class/mtd") {
			t.Fatalf("command %q without a layout policy", command)
		}
	}
	data := string(readFileFixture(t, filepath.Join(options.OutputDir, "manifest.json")))
	if manifest.SchemaVersion != 1 || len(manifest.Partitions) != 4 || strings.Contains(data, `"type"`) || strings.Contains(data, `"not_read"`) {
		t.Fatalf("schema = %d, manifest = %s", manifest.SchemaVersion, data)
	}
}

// A type that cannot be read or is not one the policy names stops the backup before any partition is opened.
func TestCreateLayoutPolicyFailsClosedBeforeReading(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		policy  backup.LayoutPolicy
		mutate  func(*layoutShell)
		message string
	}{
		{name: "unknown type string", policy: rd08Policy, mutate: func(s *layoutShell) { s.types[3] = "weird" }, message: "MTD 3 has an unrecognized type"},
		{name: "type read fails", policy: rd08Policy, mutate: func(s *layoutShell) { delete(s.types, 1) }, message: "cannot read the type of MTD 1: exit status 1"},
		{name: "type read transport error", policy: rd08Policy, mutate: func(s *layoutShell) {
			s.typeErr = map[int]error{2: &device.Error{Code: device.CodeRemoteCommandFailed, Message: "SSH connection is closed"}}
		}, message: "cannot read the type of MTD 2: REMOTE_COMMAND_FAILED: SSH connection is closed"},
		{name: "known type the policy does not read", policy: rd08Policy, mutate: func(s *layoutShell) { s.types[0] = "nor" }, message: "MTD 0 has type nor"},
		{name: "UBI volume without recording", policy: backup.LayoutPolicy{ReadTypes: []string{"nand"}}, mutate: func(*layoutShell) {}, message: "MTD 2 has type ubi"},
		{name: "nothing to read", policy: rd08Policy, mutate: func(s *layoutShell) { s.types[0], s.types[1] = "ubi", "ubi" }, message: "no MTD device to read"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			remote := newLayoutShell()
			tc.mutate(remote)
			_, err := backup.Create(t.Context(), remote, layoutOptions(t, tc.policy, 1<<20))
			assertBackupCode(t, err, device.CodeBackupLayoutMismatch)
			if !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("error = %v, want %q", err, tc.message)
			}
			for _, command := range remote.commands {
				if strings.HasPrefix(command, "test -r ") || strings.HasPrefix(command, "cat /dev/") {
					t.Fatalf("partition command %q before the layout was accepted", command)
				}
			}
		})
	}
}

// Spec §14.2: a failed read keeps what the router said, in the error and in backup-report.json.
func TestCreateKeepsTheRouterErrorOfAFailedRead(t *testing.T) {
	t.Parallel()

	busy := remoteFailure(1, "cat: can't open '/dev/mtd1': Resource busy\n")
	cases := []struct {
		name    string
		errs    []error
		message string
	}{
		{name: "same cause twice", errs: []error{busy, busy}, message: "MTD 1 download failed: exit status 1: cat: can't open '/dev/mtd1': Resource busy"},
		{
			name: "retry fails differently", errs: []error{busy, &device.Error{Code: device.CodeRemoteCommandFailed, Message: "SSH connection is closed"}},
			message: "MTD 1 download failed: exit status 1: cat: can't open '/dev/mtd1': Resource busy; retry: REMOTE_COMMAND_FAILED: SSH connection is closed",
		},
		{
			name: "control characters and long output", errs: []error{remoteFailure(2, "bad\x1b[31m\xff "+strings.Repeat("x", 300)+"\nsecond line"), remoteFailure(2, "bad\x1b[31m\xff "+strings.Repeat("x", 300)+"\nsecond line")},
			message: "MTD 1 download failed: exit status 2: bad?[31m? " + strings.Repeat("x", 160-len("bad?[31m? ")),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			remote := newLayoutShell()
			remote.streamErrs = map[string][]error{"/dev/mtd1": tc.errs}
			options := layoutOptions(t, rd08Policy, 1<<20)
			_, err := backup.Create(t.Context(), remote, options)
			assertBackupCode(t, err, device.CodeBackupIncomplete)
			if !strings.HasSuffix(err.Error(), tc.message) {
				t.Fatalf("error = %q, want it to end with %q", err, tc.message)
			}
			var report struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(readFileFixture(t, filepath.Join(options.OutputDir, "backup-report.json")), &report); err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(report.Error, tc.message) || strings.Contains(report.Error, "second line") {
				t.Fatalf("backup-report.json error = %q, want it to end with %q", report.Error, tc.message)
			}
		})
	}
}

// A cancellation during a read is reported as the cancellation (normalized to CANCELED), without a retry.
func TestCreateCanceledDuringAReadReportsTheCancellation(t *testing.T) {
	t.Parallel()

	remote := newLayoutShell()
	ctx, cancel := context.WithCancel(t.Context())
	remote.cancel, remote.cancelNode = cancel, "/dev/mtd1"
	_, err := backup.Create(ctx, remote, layoutOptions(t, rd08Policy, 1<<20))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want one wrapping context.Canceled", err)
	}
	if reads := commandsTouching(remote.commands, "/dev/mtd1"); len(reads) != 2 { // test -r and one cat
		t.Fatalf("commands for MTD 1 = %q, want no retry after the cancellation", reads)
	}
}

// A readability check that fails for another reason than the node being unreadable is reported as that failure.
func TestCreateReportsAFailedReadabilityCheck(t *testing.T) {
	t.Parallel()

	remote := newLayoutShell()
	remote.testErr = map[string]error{"/dev/mtd1": &device.Error{Code: device.CodeRemoteCommandFailed, Message: "SSH connection is closed"}}
	_, err := backup.Create(t.Context(), remote, layoutOptions(t, rd08Policy, 1<<20))
	assertBackupCode(t, err, device.CodeBackupIncomplete)
	if !strings.Contains(err.Error(), "cannot check MTD 1: REMOTE_COMMAND_FAILED: SSH connection is closed") || strings.Contains(err.Error(), "no readable node") {
		t.Fatalf("error = %v", err)
	}
}

// Spec §14.6: schema 2 accepts an unread entry only for a UBI volume and still needs at least one read entry.
func TestVerifySchemaTwoRules(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		mutate  func(*backup.Manifest)
		message string
	}{
		{name: "raw partition marked unread", mutate: func(m *backup.Manifest) {
			m.Partitions[1].NotRead, m.Partitions[1].Source, m.Partitions[1].File, m.Partitions[1].SHA256 = "ubi_volume", "", "", ""
		}, message: "MTD 1 is unread but has type nand"},
		{name: "UBI volume with a file", mutate: func(m *backup.Manifest) {
			m.Partitions[2].NotRead, m.Partitions[2].File = "", "partitions/mtd02_kernel.bin"
		}, message: "MTD 2 has type ubi but is not recorded as unread"},
		{name: "unread entry keeps a file", mutate: func(m *backup.Manifest) { m.Partitions[3].File = "partitions/mtd03_cfg.bin" }, message: "unread MTD 3 names a file"},
		{name: "unknown not_read reason", mutate: func(m *backup.Manifest) { m.Partitions[3].NotRead = "busy" }, message: "MTD 3 has an invalid not_read reason"},
		{name: "unknown type", mutate: func(m *backup.Manifest) { m.Partitions[0].Type = "weird" }, message: "MTD 0 has an invalid type"},
		{name: "missing type", mutate: func(m *backup.Manifest) { m.Partitions[0].Type = "" }, message: "MTD 0 has an invalid type"},
		{name: "nothing read", mutate: func(m *backup.Manifest) {
			for i := range m.Partitions {
				m.Partitions[i].Type, m.Partitions[i].NotRead, m.Partitions[i].Source, m.Partitions[i].File, m.Partitions[i].SHA256 = "ubi", "ubi_volume", "", "", ""
			}
		}, message: "manifest reads no partition"},
		{name: "schema 1 with a type", mutate: func(m *backup.Manifest) { m.SchemaVersion = 1 }, message: "schema 1 manifest records a type"},
		{name: "schema 3", mutate: func(m *backup.Manifest) { m.SchemaVersion = 3 }, message: "unsupported schema"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			directory := createLayoutBackup(t)
			manifest := readManifestFixture(t, directory)
			tc.mutate(&manifest)
			writeJSONFixture(t, filepath.Join(directory, "manifest.json"), manifest)
			resignSums(t, directory)
			err := backup.Verify(directory)
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("Verify() error = %v, want %q", err, tc.message)
			}
		})
	}
}

// SHA256SUMS of a schema-2 backup covers no path for an unread entry.
func TestVerifySchemaTwoRejectsASumForAnUnreadEntry(t *testing.T) {
	t.Parallel()

	directory := createLayoutBackup(t)
	writeFixture(t, filepath.Join(directory, "partitions", "mtd03_cfg.bin"), []byte{8, 8, 8, 8, 8})
	sums := string(readFileFixture(t, filepath.Join(directory, "SHA256SUMS")))
	sums += fmt.Sprintf("%s  %s\n", hashFixture([]byte{8, 8, 8, 8, 8}), "partitions/mtd03_cfg.bin")
	writeFixture(t, filepath.Join(directory, "SHA256SUMS"), []byte(sums))
	assertBackupCode(t, backup.Verify(directory), device.CodeBackupLayoutMismatch)
}

func createLayoutBackup(t *testing.T) string {
	t.Helper()
	options := layoutOptions(t, rd08Policy, 1<<20)
	if _, err := backup.Create(t.Context(), newLayoutShell(), options); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	return options.OutputDir
}

// resignSums recomputes SHA256SUMS for the paths it lists, so a test reaches the manifest rules it targets.
func resignSums(t *testing.T, directory string) {
	t.Helper()
	sums := string(readFileFixture(t, filepath.Join(directory, "SHA256SUMS")))
	var text strings.Builder
	for _, line := range strings.Split(strings.TrimSpace(sums), "\n") {
		relative := line[66:]
		data := readFileFixture(t, filepath.Join(directory, filepath.FromSlash(relative)))
		fmt.Fprintf(&text, "%s  %s\n", hashFixture(data), relative)
	}
	if err := os.WriteFile(filepath.Join(directory, "SHA256SUMS"), []byte(text.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}
