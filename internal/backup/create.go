package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sunerpy/router-tools/internal/device"
	"github.com/sunerpy/router-tools/internal/transport/shell"
)

// CreateOptions controls one new, non-overwriting backup directory.
type CreateOptions struct {
	OutputDir   string
	ToolVersion string
	Device      DeviceIdentity
	BootID      string
	Now         func() time.Time
	FreeSpace   func(string) (uint64, error)
	// Layout decides by sysfs type which MTD devices are read. The zero value reads every device (schema 1).
	Layout LayoutPolicy
}

// LayoutPolicy is set by an adapter whose exact profile proved its flash layout.
type LayoutPolicy struct {
	// ReadTypes are the raw flash types read in full (RD08 1.1.96: "nand").
	ReadTypes []string
	// RecordUBIVolumes records the MTD devices gluebi creates for UBI volumes (type "ubi") without opening them:
	// their bytes are inside the raw partitions, and the device of a mounted UBIFS volume cannot be opened.
	RecordUBIVolumes bool
}

func (p LayoutPolicy) enabled() bool { return len(p.ReadTypes) > 0 || p.RecordUBIVolumes }

// notReadUBIVolume is the only reason a schema-2 entry may be recorded without being read.
const notReadUBIVolume = "ubi_volume"

// mtdTypes are the values the kernel's mtd_type_show prints for /sys/class/mtd/mtdN/type.
var mtdTypes = map[string]struct{}{
	"absent": {}, "ram": {}, "rom": {}, "nor": {}, "nand": {}, "dataflash": {}, "ubi": {}, "mlc-nand": {}, "unknown": {},
}

// Create downloads every declared partition through bounded SSH streams. With a layout policy it reads the raw
// flash partitions and records the UBI-emulated devices without reading them (schema 2).
func Create(ctx context.Context, remote shell.StreamingShell, options CreateOptions) (manifest Manifest, resultErr error) {
	if remote == nil || options.OutputDir == "" {
		return manifest, &device.Error{Code: device.CodeInvalidArgument, Message: "backup output and streaming shell are required"}
	}
	if _, err := os.Lstat(options.OutputDir); err == nil {
		return manifest, &device.Error{Code: device.CodeInvalidArgument, Message: "backup output directory must not already exist"}
	} else if !os.IsNotExist(err) {
		return manifest, err
	}
	if err := os.MkdirAll(options.OutputDir, 0o700); err != nil {
		return manifest, err
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.FreeSpace == nil {
		options.FreeSpace = availableSpace
	}
	if options.ToolVersion == "" {
		options.ToolVersion = "dev"
	}
	if err := os.Mkdir(filepath.Join(options.OutputDir, "partitions"), 0o700); err != nil {
		return manifest, err
	}
	defer func() {
		report := map[string]any{"schema_version": 1, "operation": "backup create", "complete": resultErr == nil}
		if resultErr != nil {
			report["error"] = resultErr.Error()
		}
		data, _ := json.MarshalIndent(report, "", "  ")
		_ = os.WriteFile(filepath.Join(options.OutputDir, "backup-report.json"), data, 0o600)
	}()

	mtdResult, err := remote.Run(ctx, "cat /proc/mtd", shell.RunOptions{})
	if err != nil {
		return manifest, device.WrapError(device.CodeRemoteCommandFailed, "cannot read /proc/mtd: "+remoteSummary(err), err)
	}
	mtdText := string(mtdResult.Stdout)
	partitions, err := ParseMTD(mtdText)
	if err != nil {
		return manifest, device.WrapError(device.CodeBackupLayoutMismatch, "invalid device MTD layout", err)
	}
	if err := writeFullFile(filepath.Join(options.OutputDir, "mtd.txt"), []byte(mtdText), 0o600); err != nil {
		return manifest, err
	}
	schema := 1
	if options.Layout.enabled() {
		schema = 2
		if err := classify(ctx, remote, partitions, options.Layout); err != nil {
			return manifest, err
		}
	}
	var total uint64
	for _, partition := range partitions {
		if partition.NotRead != "" {
			continue
		}
		if partition.Size > uint64(1<<63-1) {
			return manifest, &device.Error{Code: device.CodeBackupLayoutMismatch, Message: "MTD partition exceeds the streaming limit"}
		}
		if ^uint64(0)-total < partition.Size {
			return manifest, &device.Error{Code: device.CodeBackupLayoutMismatch, Message: "total MTD size overflows uint64"}
		}
		total += partition.Size
	}
	margin := total / 10
	if total > ^uint64(0)-margin {
		return manifest, &device.Error{Code: device.CodeBackupLayoutMismatch, Message: "backup disk requirement overflows uint64"}
	}
	required := total + margin
	free, err := options.FreeSpace(options.OutputDir)
	if err != nil {
		return manifest, err
	}
	if free < required {
		return manifest, &device.Error{Code: device.CodeBackupIncomplete, Message: fmt.Sprintf("insufficient disk space: need %d bytes, have %d", required, free)}
	}

	manifest = Manifest{
		SchemaVersion: schema,
		ToolVersion:   options.ToolVersion,
		CreatedAt:     options.Now().UTC(),
		Device:        options.Device,
		BootID:        options.BootID,
		MTDTextFile:   "mtd.txt",
	}
	for _, partition := range partitions {
		if partition.NotRead != "" {
			manifest.Partitions = append(manifest.Partitions, partition)
			continue
		}
		source, err := readableMTDNode(ctx, remote, partition.Index)
		if err != nil {
			return Manifest{}, err
		}
		downloaded, err := downloadPartition(ctx, remote, options.OutputDir, partition, source)
		if err != nil {
			return Manifest{}, err
		}
		manifest.Partitions = append(manifest.Partitions, downloaded)
	}
	manifest.Complete = true
	manifestData, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return Manifest{}, err
	}
	manifestTemp := filepath.Join(options.OutputDir, "manifest.json.tmp")
	if err := writeFullFile(manifestTemp, manifestData, 0o600); err != nil {
		return Manifest{}, err
	}
	sumsTemp, err := writeSums(options.OutputDir, manifest, "manifest.json.tmp")
	if err != nil {
		return Manifest{}, err
	}
	if err := os.Rename(sumsTemp, filepath.Join(options.OutputDir, "SHA256SUMS")); err != nil {
		return Manifest{}, err
	}
	if err := os.Rename(manifestTemp, filepath.Join(options.OutputDir, "manifest.json")); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

// classify reads every device's sysfs type before anything is read and fails closed on a type the policy
// neither reads nor records, so a backup never silently leaves out a raw partition.
func classify(ctx context.Context, remote shell.StreamingShell, partitions []Partition, policy LayoutPolicy) error {
	reads := 0
	for i := range partitions {
		partition := &partitions[i]
		result, err := remote.Run(ctx, fmt.Sprintf("cat /sys/class/mtd/mtd%d/type", partition.Index), shell.RunOptions{OutputLimit: 64})
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return device.WrapError(device.CodeBackupIncomplete, "backup stopped", ctxErr)
			}
			return device.WrapError(device.CodeBackupLayoutMismatch,
				fmt.Sprintf("cannot read the type of MTD %d: %s", partition.Index, remoteSummary(err)), err)
		}
		value := strings.TrimSpace(string(result.Stdout))
		if _, known := mtdTypes[value]; !known {
			return &device.Error{Code: device.CodeBackupLayoutMismatch, Message: fmt.Sprintf("MTD %d has an unrecognized type", partition.Index)}
		}
		partition.Type = value
		switch {
		case value == "ubi" && policy.RecordUBIVolumes:
			partition.NotRead = notReadUBIVolume
		case slices.Contains(policy.ReadTypes, value):
			reads++
		default:
			return &device.Error{
				Code:    device.CodeBackupLayoutMismatch,
				Message: fmt.Sprintf("MTD %d has type %s, which this profile neither reads nor records", partition.Index, value),
			}
		}
	}
	if reads == 0 {
		return &device.Error{Code: device.CodeBackupLayoutMismatch, Message: "the layout has no MTD device to read"}
	}
	return nil
}

func readableMTDNode(ctx context.Context, remote shell.StreamingShell, index int) (string, error) {
	for _, node := range []string{fmt.Sprintf("/dev/mtd%d", index), fmt.Sprintf("/dev/mtdblock%d", index)} {
		_, err := remote.Run(ctx, "test -r "+node, shell.RunOptions{})
		if err == nil {
			return node, nil
		}
		// Only an answer from the router says the node is unreadable; anything else is its own failure.
		var remoteErr *shell.RemoteCommandError
		if !errors.As(err, &remoteErr) {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return "", device.WrapError(device.CodeBackupIncomplete, fmt.Sprintf("MTD %d download stopped", index), ctxErr)
			}
			return "", device.WrapError(device.CodeBackupIncomplete, fmt.Sprintf("cannot check MTD %d: %s", index, remoteSummary(err)), err)
		}
	}
	return "", &device.Error{Code: device.CodeBackupIncomplete, Message: fmt.Sprintf("MTD %d has no readable node", index)}
}

func downloadPartition(ctx context.Context, remote shell.StreamingShell, root string, partition Partition, source string) (Partition, error) {
	partition.Source = source
	partition.File = filepath.ToSlash(filepath.Join("partitions", fmt.Sprintf("mtd%02d_%s.bin", partition.Index, safeMTDName(partition.Name))))
	partial := filepath.Join(root, filepath.FromSlash(partition.File)) + ".partial"
	final := filepath.Join(root, filepath.FromSlash(partition.File))
	var firstErr error
	var summaries []string
	for attempt := 0; attempt < 2; attempt++ {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return partition, device.WrapError(device.CodeBackupIncomplete, fmt.Sprintf("MTD %d download stopped", partition.Index), ctxErr)
		}
		_ = os.Remove(partial)
		file, err := os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return partition, err
		}
		hash := sha256.New()
		counter := &countingWriter{}
		writer := io.MultiWriter(file, hash, counter)
		result, streamErr := remote.Stream(ctx, "cat "+source, writer, int64(partition.Size)+1)
		if streamErr == nil && result.ExitCode != 0 {
			streamErr = &shell.RemoteCommandError{Result: result}
		}
		syncErr := file.Sync()
		closeErr := file.Close()
		if streamErr == nil && counter.count != int64(partition.Size) {
			streamErr = &device.Error{Code: device.CodeBackupIncomplete, Message: fmt.Sprintf("MTD %d length mismatch: got %d, want %d", partition.Index, counter.count, partition.Size)}
		}
		if streamErr == nil && syncErr != nil {
			streamErr = syncErr
		}
		if streamErr == nil && closeErr != nil {
			streamErr = closeErr
		}
		if streamErr == nil {
			partition.SHA256 = hex.EncodeToString(hash.Sum(nil))
			if err := os.Rename(partial, final); err != nil {
				return partition, err
			}
			return partition, nil
		}
		// A canceled read is not retried; it is reported as the cancellation.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return partition, device.WrapError(device.CodeBackupIncomplete, fmt.Sprintf("MTD %d download stopped", partition.Index), ctxErr)
		}
		if firstErr == nil {
			firstErr = streamErr
		}
		summaries = append(summaries, remoteSummary(streamErr))
	}
	// Spec §14.2: the first attempt's cause is kept even when the retry fails differently.
	message := fmt.Sprintf("MTD %d download failed: %s", partition.Index, summaries[0])
	if len(summaries) > 1 && summaries[1] != summaries[0] {
		message += "; retry: " + summaries[1]
	}
	return partition, device.WrapError(device.CodeBackupIncomplete, message, firstErr)
}

// stderrSummaryLimit caps the router's stderr line kept in an error.
const stderrSummaryLimit = 160

// remoteSummary says why a fixed backup command failed. The stderr of these fixed commands carries no secret;
// only its first line is kept, made printable and capped.
func remoteSummary(err error) string {
	var remoteErr *shell.RemoteCommandError
	if errors.As(err, &remoteErr) {
		summary := fmt.Sprintf("exit status %d", remoteErr.Result.ExitCode)
		if line := stderrLine(remoteErr.Result.Stderr); line != "" {
			summary += ": " + line
		}
		return summary
	}
	var deviceErr *device.Error
	if errors.As(err, &deviceErr) {
		return deviceErr.Error()
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return "local file error"
	}
	return "transport error"
}

func stderrLine(stderr []byte) string {
	line, _, _ := strings.Cut(string(stderr), "\n")
	line = strings.ToValidUTF8(strings.TrimSpace(line), "?")
	line = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, line)
	if len(line) > stderrSummaryLimit {
		cut := stderrSummaryLimit
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		line = line[:cut]
	}
	return strings.TrimSpace(line)
}

type countingWriter struct{ count int64 }

func (w *countingWriter) Write(data []byte) (int, error) {
	w.count += int64(len(data))
	return len(data), nil
}

var unsafeMTDName = regexp.MustCompile(`[^a-zA-Z0-9._-]`)

func safeMTDName(name string) string {
	name = unsafeMTDName.ReplaceAllString(name, "_")
	if name == "" {
		return "unnamed"
	}
	return name
}

func writeSums(root string, manifest Manifest, manifestTemp string) (string, error) {
	paths := []string{manifest.MTDTextFile, "manifest.json"}
	for _, partition := range manifest.Partitions {
		if partition.NotRead == "" {
			paths = append(paths, partition.File)
		}
	}
	sort.Strings(paths)
	var text strings.Builder
	for _, relative := range paths {
		hashPath := relative
		if relative == "manifest.json" {
			hashPath = manifestTemp
		}
		_, hash, err := hashRegularFile(root, hashPath)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&text, "%s  %s\n", hash, relative)
	}
	temporary := filepath.Join(root, "SHA256SUMS.tmp")
	if err := writeFullFile(temporary, []byte(text.String()), 0o600); err != nil {
		return "", err
	}
	return temporary, nil
}

func writeFullFile(path string, data []byte, mode os.FileMode) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
