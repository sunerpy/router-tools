package rd08v1196

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/sunerpy/router-tools/internal/app"
	"github.com/sunerpy/router-tools/internal/device"
)

// sshSoftShell is a root SSH shell whose handshake verified `verified`; the router's live and saved Dropbear key
// files hold the public keys below. Telnet shells are plain fakeCommandShells without HostKeyFingerprint.
type sshSoftShell struct {
	*fakeCommandShell
	verified string
}

func (s *sshSoftShell) HostKeyFingerprint() string { return s.verified }

type routerKeys struct {
	live, saved ssh.PublicKey // saved nil: no saved copy
}

func newPublicKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	public, err := ssh.NewPublicKey(private.Public())
	if err != nil {
		t.Fatal(err)
	}
	return public
}

func dropbearPublic(key ssh.PublicKey) string {
	return "Public key portion is:\n" + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))) + " root@XiaoQiang\nFingerprint: sha1!! 00:11\n"
}

// keyedSoftShell answers soft-persistence commands like softSuccessShell and the key commands from keys.
func keyedSoftShell(keys *routerKeys, installed bool) *fakeCommandShell {
	remote := softSuccessShell(installed)
	base := remote.handler
	remote.handler = func(command string) commandFixture {
		switch command {
		case "dropbearkey -y -f " + liveHostKey:
			return commandFixture{stdout: dropbearPublic(keys.live)}
		case "dropbearkey -y -f " + savedHostKey:
			if keys.saved == nil {
				return commandFixture{code: 1}
			}
			return commandFixture{stdout: dropbearPublic(keys.saved)}
		case "test -s " + savedHostKey:
			if keys.saved == nil {
				return commandFixture{code: 1}
			}
			return commandFixture{}
		case "cmp -s " + liveHostKey + " " + savedHostKey:
			if keys.saved == nil || string(keys.saved.Marshal()) != string(keys.live.Marshal()) {
				return commandFixture{code: 1}
			}
			return commandFixture{}
		}
		if strings.HasPrefix(command, "cp "+liveHostKey+" ") {
			keys.saved = keys.live
			return commandFixture{}
		}
		return base(command)
	}
	return remote
}

// firstWrite returns the first command that changes the router, judged by how the command starts.
func firstWrite(commands []string) string {
	for _, command := range commands {
		for _, prefix := range []string{"mkdir ", "printf ", "cp ", "uci set", "uci delete", "mv ", "chmod ", "rm ", "rmdir "} {
			if strings.HasPrefix(command, prefix) {
				return command
			}
		}
	}
	return ""
}

func TestAutoSSHScriptKeepsTheHostKey(t *testing.T) {
	t.Parallel()

	for _, line := range []string{
		"key=/data/auto_ssh/dropbear_rsa_host_key\n",
		"cp \"$key\" /etc/dropbear/dropbear_rsa_host_key && chmod 0600 /etc/dropbear/dropbear_rsa_host_key\n",
	} {
		if !strings.Contains(autoSSHScript, line) {
			t.Fatalf("script lacks %q", line)
		}
	}
	if strings.Index(autoSSHScript, "cp \"$key\"") > strings.Index(autoSSHScript, "/etc/init.d/dropbear restart") {
		t.Fatal("the key is restored after Dropbear restarts")
	}
}

// Spec §12.3: over SSH the install saves the router's live key file, after checking that it is the key this
// connection verified, before the UCI include that activates the script.
func TestSoftInstallSavesTheVerifiedHostKey(t *testing.T) {
	t.Parallel()

	key := newPublicKey(t)
	keys := &routerKeys{live: key}
	remote := &sshSoftShell{fakeCommandShell: keyedSoftShell(keys, false), verified: ssh.FingerprintSHA256(key)}
	result, err := installSoft(t.Context(), remote)
	if err != nil {
		t.Fatalf("installSoft() error = %v", err)
	}
	if !result.Verified || !result.HostKeySaved || result.Outcome != "installed" || len(result.Warnings) != 0 {
		t.Fatalf("result = %+v", result)
	}
	commands := remote.commands
	check := indexContaining(commands, "dropbearkey -y -f "+liveHostKey)
	firstWrite := indexContaining(commands, "mkdir -p /data/auto_ssh")
	move := indexContaining(commands, "mv /data/auto_ssh/.auto_ssh.sh.rd08ctl.tmp")
	copyKey := indexContaining(commands, "cp "+liveHostKey+" "+savedHostKeyTemp+" && chmod 0600 "+savedHostKeyTemp+" && mv "+savedHostKeyTemp+" "+savedHostKey)
	compare := indexContaining(commands, "cmp -s "+liveHostKey+" "+savedHostKey)
	uci := indexContaining(commands, "uci set firewall.auto_ssh=include")
	if check < 0 || firstWrite < check || move < firstWrite || copyKey < move || compare < copyKey || uci < compare {
		t.Fatalf("order: check %d, first write %d, script %d, key copy %d, cmp %d, uci %d\n%q", check, firstWrite, move, copyKey, compare, uci, commands)
	}
	if indexContaining(commands[uci:], "dropbearkey -y -f "+savedHostKey) < 0 {
		t.Fatalf("the saved key was not verified after the install: %q", commands)
	}
}

// A live key file that is not the key this connection verified is never saved, and nothing is written.
func TestSoftInstallRefusesAKeyFileThatIsNotTheVerifiedKey(t *testing.T) {
	t.Parallel()

	keys := &routerKeys{live: newPublicKey(t)}
	remote := &sshSoftShell{fakeCommandShell: keyedSoftShell(keys, false), verified: ssh.FingerprintSHA256(newPublicKey(t))}
	result, err := installSoft(t.Context(), remote)
	var deviceErr *device.Error
	if !errors.As(err, &deviceErr) || deviceErr.Code != device.CodeHostKeyMismatch {
		t.Fatalf("error = %T %v", err, err)
	}
	if result.WriteStarted {
		t.Fatal("WriteStarted after a refused key check")
	}
	if write := firstWrite(remote.commands); write != "" {
		t.Fatalf("write %q after the key check failed: %q", write, remote.commands)
	}
}

// Everything in place, including the verified key: nothing is written.
func TestSoftInstallWithTheSavedKeyIsAlreadyInstalled(t *testing.T) {
	t.Parallel()

	key := newPublicKey(t)
	keys := &routerKeys{live: key, saved: key}
	remote := &sshSoftShell{fakeCommandShell: keyedSoftShell(keys, true), verified: ssh.FingerprintSHA256(key)}
	result, err := installSoft(t.Context(), remote)
	if err != nil {
		t.Fatalf("installSoft() error = %v", err)
	}
	if result.Outcome != "already_installed" || !result.HostKeySaved || result.WriteStarted {
		t.Fatalf("result = %+v", result)
	}
	if write := firstWrite(remote.commands); write != "" {
		t.Fatalf("write %q although everything was installed", write)
	}
}

// Script and UCI installed by 0.1.x or without a saved key: the install repairs it and saves the key.
func TestSoftInstallRepairsAMissingSavedKey(t *testing.T) {
	t.Parallel()

	key := newPublicKey(t)
	keys := &routerKeys{live: key}
	remote := &sshSoftShell{fakeCommandShell: keyedSoftShell(keys, true), verified: ssh.FingerprintSHA256(key)}
	result, err := installSoft(t.Context(), remote)
	if err != nil {
		t.Fatalf("installSoft() error = %v", err)
	}
	if result.Outcome != "installed" || !result.HostKeySaved || keys.saved == nil {
		t.Fatalf("result = %+v, saved = %v", result, keys.saved != nil)
	}
}

// Over Telnet no SSH key was verified: the key is neither read nor saved, script and UCI are installed as
// before, and the result says so.
func TestSoftInstallOverTelnetLeavesTheKeyAlone(t *testing.T) {
	t.Parallel()

	keys := &routerKeys{live: newPublicKey(t)}
	remote := keyedSoftShell(keys, false)
	result, err := installSoft(t.Context(), remote)
	if err != nil {
		t.Fatalf("installSoft() error = %v", err)
	}
	if result.Outcome != "installed" || !result.Verified || result.HostKeySaved || keys.saved != nil {
		t.Fatalf("result = %+v", result)
	}
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "Telnet") || !strings.Contains(result.Warnings[0], "host key was neither checked nor saved") {
		t.Fatalf("warnings = %q", result.Warnings)
	}
	for _, command := range remote.commands {
		if strings.Contains(command, "dropbear_rsa_host_key") {
			t.Fatalf("key command %q over Telnet", command)
		}
	}
}

// Spec §12.5: the inspector reports a saved key that is missing or not the verified one, and an install fixes it.
func TestInspectSoftReportsKeyDrift(t *testing.T) {
	t.Parallel()

	key := newPublicKey(t)
	for name, tc := range map[string]struct {
		saved ssh.PublicKey
		want  app.SoftState
	}{
		"saved key matches": {saved: key, want: app.SoftInstalledVerified},
		"no saved key":      {want: app.SoftKeyDrift},
		"another saved key": {saved: newPublicKey(t), want: app.SoftKeyDrift},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			keys := &routerKeys{live: key, saved: tc.saved}
			remote := &sshSoftShell{fakeCommandShell: keyedSoftShell(keys, true), verified: ssh.FingerprintSHA256(key)}
			state, err := inspectSoft(t.Context(), remote)
			if err != nil || state != tc.want {
				t.Fatalf("inspectSoft() = %q, %v; want %q", state, err, tc.want)
			}
		})
	}
}

// Reboot verification after a reboot checks that the router serves the saved key.
func TestVerifySoftChecksTheSavedKey(t *testing.T) {
	t.Parallel()

	key := newPublicKey(t)
	keys := &routerKeys{live: key, saved: newPublicKey(t)}
	remote := &sshSoftShell{fakeCommandShell: keyedSoftShell(keys, true), verified: ssh.FingerprintSHA256(key)}
	err := verifySoft(t.Context(), remote)
	var deviceErr *device.Error
	if !errors.As(err, &deviceErr) || deviceErr.Code != device.CodeHostKeyMismatch || !strings.Contains(err.Error(), "saved SSH host key") {
		t.Fatalf("verifySoft() error = %v", err)
	}
}

// Spec §12.6: removal also deletes the saved key and reads back that it is gone.
func TestSoftRemoveDeletesTheSavedKey(t *testing.T) {
	t.Parallel()

	remote := softSuccessShell(true)
	if _, err := removeSoft(t.Context(), remote); err != nil {
		t.Fatalf("removeSoft() error = %v", err)
	}
	remove := indexContaining(remote.commands, "rm -f ")
	if remove < 0 || !strings.Contains(remote.commands[remove], savedHostKey) || !strings.Contains(remote.commands[remove], savedHostKeyTemp) {
		t.Fatalf("rm = %q", remote.commands)
	}
	readBack := indexContaining(remote.commands, "test ! -e "+savedHostKey)
	if readBack < remove {
		t.Fatalf("saved key not read back after removal: %q", remote.commands)
	}
}
