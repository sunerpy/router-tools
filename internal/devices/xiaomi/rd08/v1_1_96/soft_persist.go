package rd08v1196

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/sunerpy/router-tools/internal/app"
	"github.com/sunerpy/router-tools/internal/device"
	"github.com/sunerpy/router-tools/internal/transport/shell"
	"github.com/sunerpy/router-tools/internal/transport/sshtransport"
)

const (
	autoSSHPath = "/data/auto_ssh/auto_ssh.sh"
	autoSSHTemp = "/data/auto_ssh/.auto_ssh.sh.rd08ctl.tmp"
	// liveHostKey is the key file Dropbear serves; /etc is a RAM disk, so the firmware generates a new one after
	// every boot. savedHostKey is soft persistence's copy, which the script restores before Dropbear starts.
	liveHostKey      = "/etc/dropbear/dropbear_rsa_host_key"
	savedHostKey     = "/data/auto_ssh/dropbear_rsa_host_key"
	savedHostKeyTemp = "/data/auto_ssh/.dropbear_rsa_host_key.rd08ctl.tmp"
	autoSSHHash      = "21b5feff0cf18dad0460cca865be337a0e65dea220a0083730d67a8c585304b8"
	// autoSSHScript restores the saved host key before Dropbear starts, so its init skips key generation.
	autoSSHScript = "#!/bin/sh\n" +
		"# auto_ssh: restore dropbear access at boot\n" +
		"sleep 5\n" +
		"sed -i 's/channel=.*/channel=\"debug\"/g' /etc/init.d/dropbear || exit 1\n" +
		"key=/data/auto_ssh/dropbear_rsa_host_key\n" +
		"if [ -s \"$key\" ]; then\n" +
		"mkdir -p /etc/dropbear && chmod 0700 /etc/dropbear && cp \"$key\" /etc/dropbear/dropbear_rsa_host_key && chmod 0600 /etc/dropbear/dropbear_rsa_host_key\n" +
		"fi\n" +
		"/etc/init.d/dropbear restart\n"
	// telnetKeyWarning: a Telnet shell verified no SSH key, so none can be bound to the saved copy.
	telnetKeyWarning = "this run used Telnet, so the router's SSH host key was neither checked nor saved; without a saved key the router presents a new key after every reboot, until soft persistence is installed again over SSH"
)

// hostKeyReporter is an SSH shell that knows the host key its handshake verified; Telnet shells are not.
type hostKeyReporter interface{ HostKeyFingerprint() string }

var _ hostKeyReporter = (*sshtransport.Shell)(nil)

// verifiedHostKey is the SHA-256 fingerprint the connection verified, or "" for a shell without one.
func verifiedHostKey(remote shell.Shell) string {
	if reporter, ok := remote.(hostKeyReporter); ok {
		return reporter.HostKeyFingerprint()
	}
	return ""
}

// keyFileFingerprint reads the public part of a Dropbear key file with dropbearkey -y, which prints no private
// material. readable is false when the file has no valid key; err reports a failure to run the check.
func keyFileFingerprint(ctx context.Context, remote shell.Shell, path string) (fingerprint string, readable bool, err error) {
	result, err := remote.Run(ctx, "dropbearkey -y -f "+path, shell.RunOptions{})
	if err != nil {
		var remoteErr *shell.RemoteCommandError
		if errors.As(err, &remoteErr) {
			return "", false, nil
		}
		return "", false, device.WrapError(device.CodeRemoteCommandFailed, "cannot read the public part of "+path, err)
	}
	for _, line := range strings.Split(string(result.Stdout), "\n") {
		if !strings.HasPrefix(line, "ssh-") {
			continue
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			return "", false, nil
		}
		return ssh.FingerprintSHA256(key), true, nil
	}
	return "", false, nil
}

// savedKeyMatches reports whether the saved copy exists and is the verified key; a missing or unreadable copy is
// no match.
func savedKeyMatches(ctx context.Context, remote shell.Shell, verified string) (bool, error) {
	if _, err := remote.Run(ctx, "test -s "+savedHostKey, shell.RunOptions{}); err != nil {
		var remoteErr *shell.RemoteCommandError
		if errors.As(err, &remoteErr) {
			return false, nil
		}
		return false, device.WrapError(device.CodeRemoteCommandFailed, "cannot check the saved SSH host key", err)
	}
	fingerprint, readable, err := keyFileFingerprint(ctx, remote, savedHostKey)
	if err != nil {
		return false, err
	}
	return readable && fingerprint == verified, nil
}

// keyEvidence records how the run handled the host key.
func keyEvidence(result app.SoftResult, verified string) app.SoftResult {
	if verified != "" {
		result.HostKeySaved = true
	} else {
		result.Warnings = append(result.Warnings, telnetKeyWarning)
	}
	return result
}

var expectedUCI = map[string]string{
	"firewall.auto_ssh":         "include",
	"firewall.auto_ssh.type":    "script",
	"firewall.auto_ssh.path":    autoSSHPath,
	"firewall.auto_ssh.enabled": "1",
}

func installSoft(ctx context.Context, remote shell.Shell) (app.SoftResult, error) {
	result := app.SoftResult{}
	verified := verifiedHostKey(remote)
	tools := "command -v base64 && command -v sha256sum && command -v uci && command -v sed && command -v sh && command -v chmod && command -v mv"
	if verified != "" {
		tools += " && command -v dropbearkey && command -v cp && command -v cmp"
	}
	if err := runChecked(ctx, remote, tools); err != nil {
		return result, err
	}
	if err := runChecked(ctx, remote, "test -f /etc/init.d/dropbear"); err != nil {
		return result, err
	}
	values, err := readSoftUCI(ctx, remote)
	if err != nil {
		return result, err
	}
	fullConfig := softUCIMatches(values)
	anyConfig := false
	for _, value := range values {
		anyConfig = anyConfig || value != ""
	}
	if values["firewall.auto_ssh.path"] != "" && values["firewall.auto_ssh.path"] != autoSSHPath {
		return result, &device.Error{Code: device.CodeSoftConfigConflict, Message: "firewall.auto_ssh points to a user-managed path"}
	}
	if anyConfig && !fullConfig {
		return result, &device.Error{Code: device.CodeSoftConfigConflict, Message: "firewall.auto_ssh exists with an unrecognized configuration"}
	}
	keySaved := true
	if verified != "" {
		// Spec §12.3: only the key this connection verified may be saved; the check comes before any write.
		live, readable, err := keyFileFingerprint(ctx, remote, liveHostKey)
		if err != nil {
			return result, err
		}
		if !readable || live != verified {
			return result, &device.Error{
				Code:    device.CodeHostKeyMismatch,
				Message: "the router's SSH host key file is not the key this connection verified; nothing was written",
			}
		}
		if keySaved, err = savedKeyMatches(ctx, remote, verified); err != nil {
			return result, err
		}
	}
	currentHash, err := remoteHash(ctx, remote, autoSSHPath)
	if err != nil {
		return result, err
	}
	if fullConfig && currentHash == autoSSHHash && keySaved {
		if err := verifySoft(ctx, remote); err != nil {
			return result, err
		}
		result.Outcome = "already_installed"
		result.Verified = true
		return keyEvidence(result, verified), nil
	}

	encoded := base64.StdEncoding.EncodeToString([]byte(autoSSHScript))
	result.WriteStarted = true
	transaction := []string{
		"mkdir -p /data/auto_ssh",
		"printf '%s' '" + encoded + "' | base64 -d > " + autoSSHTemp,
		"sh -n " + autoSSHTemp,
	}
	for _, command := range transaction {
		if err := runChecked(ctx, remote, command); err != nil {
			return result, err
		}
	}
	tempHash, err := remoteHashRequired(ctx, remote, autoSSHTemp)
	if err != nil {
		return result, err
	}
	if tempHash != autoSSHHash {
		return result, &device.Error{Code: device.CodeRemoteCommandFailed, Message: "temporary auto_ssh script hash mismatch"}
	}
	commands := []string{
		"chmod 0755 " + autoSSHTemp,
		"mv " + autoSSHTemp + " " + autoSSHPath,
		"rm -f " + autoSSHTemp,
	}
	if verified != "" {
		commands = append(commands,
			"cp "+liveHostKey+" "+savedHostKeyTemp+" && chmod 0600 "+savedHostKeyTemp+" && mv "+savedHostKeyTemp+" "+savedHostKey,
			"cmp -s "+liveHostKey+" "+savedHostKey,
		)
	}
	// The UCI include activates the script at boot, so it is written last.
	commands = append(commands, "uci set firewall.auto_ssh=include && uci set firewall.auto_ssh.type='script' && uci set firewall.auto_ssh.path='"+autoSSHPath+"' && uci set firewall.auto_ssh.enabled='1' && uci commit firewall")
	for _, command := range commands {
		if err := runChecked(ctx, remote, command); err != nil {
			return result, err
		}
	}
	if err := verifySoft(ctx, remote); err != nil {
		return result, err
	}
	result.Outcome = "installed"
	result.Verified = true
	return keyEvidence(result, verified), nil
}

func verifySoft(ctx context.Context, remote shell.Shell) error {
	for _, command := range []string{"test -x " + autoSSHPath, "sh -n " + autoSSHPath} {
		if err := runChecked(ctx, remote, command); err != nil {
			return err
		}
	}
	hash, err := remoteHashRequired(ctx, remote, autoSSHPath)
	if err != nil {
		return err
	}
	if hash != autoSSHHash {
		return &device.Error{Code: device.CodeRemoteCommandFailed, Message: "installed auto_ssh script hash mismatch"}
	}
	values, err := readSoftUCI(ctx, remote)
	if err != nil {
		return err
	}
	if !softUCIMatches(values) {
		return &device.Error{Code: device.CodeSoftConfigConflict, Message: "installed firewall.auto_ssh values do not match"}
	}
	// Over SSH the saved key must be the key this connection verified; Telnet verified none.
	if verified := verifiedHostKey(remote); verified != "" {
		match, err := savedKeyMatches(ctx, remote, verified)
		if err != nil {
			return err
		}
		if !match {
			return &device.Error{Code: device.CodeHostKeyMismatch, Message: "the saved SSH host key is missing or is not the key this connection verified"}
		}
	}
	return nil
}

func removeSoft(ctx context.Context, remote shell.Shell) (app.SoftResult, error) {
	result := app.SoftResult{}
	pathResult, err := remote.Run(ctx, "uci -q get firewall.auto_ssh.path", shell.RunOptions{})
	if err != nil {
		var remoteErr *shell.RemoteCommandError
		if errors.As(err, &remoteErr) && pathResult.ExitCode == 1 {
			result.Outcome = "not_installed"
			result.Verified = true
			return result, nil
		}
		return result, err
	}
	if strings.TrimSpace(string(pathResult.Stdout)) != autoSSHPath {
		return result, &device.Error{Code: device.CodeSoftConfigConflict, Message: "refusing to remove a foreign firewall include path"}
	}
	result.WriteStarted = true
	for _, command := range []string{
		"uci delete firewall.auto_ssh && uci commit firewall",
		"rm -f " + autoSSHPath + " " + autoSSHTemp + " " + savedHostKey + " " + savedHostKeyTemp,
	} {
		if err := runChecked(ctx, remote, command); err != nil {
			return result, err
		}
	}
	if err := runChecked(ctx, remote, "rmdir /data/auto_ssh"); err != nil {
		result.Warnings = append(result.Warnings, "/data/auto_ssh was not empty and was retained")
	}
	remaining, err := remote.Run(ctx, "uci -q get firewall.auto_ssh.path", shell.RunOptions{})
	if err == nil {
		return result, &device.Error{Code: device.CodeSoftConfigConflict, Message: "firewall.auto_ssh.path still exists after removal"}
	}
	var remoteErr *shell.RemoteCommandError
	if !errors.As(err, &remoteErr) || remaining.ExitCode != 1 {
		return result, err
	}
	if err := runChecked(ctx, remote, "test ! -e "+autoSSHPath+" && test ! -e "+autoSSHTemp+" && test ! -e "+savedHostKey+" && test ! -e "+savedHostKeyTemp); err != nil {
		return result, err
	}
	result.Outcome = "removed"
	result.Verified = true
	return result, nil
}

func readSoftUCI(ctx context.Context, remote shell.Shell) (map[string]string, error) {
	values := make(map[string]string, len(expectedUCI))
	for key := range expectedUCI {
		result, err := remote.Run(ctx, "uci -q get "+key, shell.RunOptions{})
		if err != nil {
			var remoteErr *shell.RemoteCommandError
			if errors.As(err, &remoteErr) && result.ExitCode == 1 {
				values[key] = ""
				continue
			}
			return nil, device.WrapError(device.CodeRemoteCommandFailed, "cannot read firewall.auto_ssh", err)
		}
		values[key] = strings.TrimSpace(string(result.Stdout))
	}
	return values, nil
}

func softUCIMatches(values map[string]string) bool {
	for key, expected := range expectedUCI {
		if values[key] != expected {
			return false
		}
	}
	return true
}

func remoteHash(ctx context.Context, remote shell.Shell, path string) (string, error) {
	exists, err := remote.Run(ctx, "test -e "+path, shell.RunOptions{})
	if err != nil {
		var remoteErr *shell.RemoteCommandError
		if errors.As(err, &remoteErr) && exists.ExitCode == 1 {
			return "", nil
		}
		return "", err
	}
	return remoteHashRequired(ctx, remote, path)
}

func remoteHashRequired(ctx context.Context, remote shell.Shell, path string) (string, error) {
	result, err := remote.Run(ctx, "sha256sum "+path, shell.RunOptions{})
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(result.Stdout))
	if len(fields) == 0 {
		return "", fmt.Errorf("sha256sum returned no hash")
	}
	return fields[0], nil
}

func runChecked(ctx context.Context, remote shell.Shell, command string) error {
	result, err := remote.Run(ctx, command, shell.RunOptions{})
	if err != nil {
		return device.WrapError(device.CodeRemoteCommandFailed, "remote soft-persistence command failed", err)
	}
	if result.ExitCode != 0 {
		return &shell.RemoteCommandError{Result: result}
	}
	return nil
}
