package hostkey_test

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/sunerpy/router-tools/internal/device"
	"github.com/sunerpy/router-tools/internal/safety/hostkey"
)

const routerAddress = "192.168.31.1:22"

var routerRemote = &net.TCPAddr{IP: net.ParseIP("192.168.31.1"), Port: 22}

// storeKnownHosts writes the router's old key plus another host's key, as TOFU would have stored them.
func storeKnownHosts(t *testing.T, old, other ssh.PublicKey) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "known_hosts")
	content := knownhosts.Line([]string{knownhosts.Normalize(routerAddress)}, old) + "\n" +
		knownhosts.Line([]string{knownhosts.Normalize("192.168.31.2:22")}, other) + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Spec §9.3 item 2: a changed key is refused with the stored and presented fingerprints, and known_hosts keeps
// the stored key. AcceptNew only covers unknown keys.
func TestPolicyRefusesAChangedKeyWithBothFingerprints(t *testing.T) {
	t.Parallel()

	old, other, presented := testPublicKey(t), testPublicKey(t), testPublicKey(t)
	for name, policy := range map[string]hostkey.Policy{
		"no change confirmation": {AcceptNew: true, Confirm: func(hostkey.Prompt) bool { return true }},
		"change answered no":     {ConfirmChange: func(hostkey.Prompt) bool { return false }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := storeKnownHosts(t, old, other)
			before, _ := os.ReadFile(path)
			policy.KnownHostsPath = path
			callback, err := policy.Callback(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			err = callback(routerAddress, routerRemote, presented)
			assertCode(t, err, device.CodeHostKeyMismatch)
			if !strings.Contains(err.Error(), ssh.FingerprintSHA256(old)) || !strings.Contains(err.Error(), ssh.FingerprintSHA256(presented)) {
				t.Fatalf("error = %v, want the stored and the presented fingerprint", err)
			}
			after, _ := os.ReadFile(path)
			if string(after) != string(before) {
				t.Fatalf("known_hosts changed:\n%s", after)
			}
		})
	}
}

// A person who confirms the change replaces the router's stored key; other hosts' keys stay.
func TestPolicyReplacesAChangedKeyAfterConfirmation(t *testing.T) {
	t.Parallel()

	old, other, presented := testPublicKey(t), testPublicKey(t), testPublicKey(t)
	path := storeKnownHosts(t, old, other)
	var asked []hostkey.Prompt
	policy := hostkey.Policy{
		KnownHostsPath: path,
		Confirm:        func(hostkey.Prompt) bool { t.Fatal("unknown-key confirmation used for a changed key"); return false },
		ConfirmChange: func(prompt hostkey.Prompt) bool {
			asked = append(asked, prompt)
			return true
		},
	}
	callback, err := policy.Callback(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := callback(routerAddress, routerRemote, presented); err != nil {
		t.Fatalf("confirmed change rejected: %v", err)
	}
	if len(asked) != 1 || asked[0].Fingerprint != ssh.FingerprintSHA256(presented) || len(asked[0].Previous) != 1 ||
		asked[0].Previous[0] != ssh.FingerprintSHA256(old) || asked[0].Address != routerAddress {
		t.Fatalf("prompts = %+v", asked)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := knownhosts.Line([]string{knownhosts.Normalize("192.168.31.2:22")}, other) + "\n" +
		knownhosts.Line([]string{knownhosts.Normalize(routerAddress)}, presented) + "\n"
	if string(content) != want {
		t.Fatalf("known_hosts =\n%s\nwant\n%s", content, want)
	}
	if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("known_hosts stat = %v, %v", info, err)
	}
	// A new connection trusts the replacement without asking.
	fresh, err := (hostkey.Policy{KnownHostsPath: path}).Callback(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := fresh(routerAddress, routerRemote, presented); err != nil {
		t.Fatalf("replaced key not trusted: %v", err)
	}
}

// Spec §9.3 item 8: a key exchange later on the same connection never asks, also not about a change; another
// key there is refused, even one known_hosts lists for the address.
func TestPolicyNeverAsksAboutAChangeOnARekey(t *testing.T) {
	t.Parallel()

	first, second := testPublicKey(t), testPublicKey(t)
	path := filepath.Join(t.TempDir(), "known_hosts")
	content := knownhosts.Line([]string{knownhosts.Normalize(routerAddress)}, first) + "\n" +
		knownhosts.Line([]string{knownhosts.Normalize(routerAddress)}, second) + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	asked := 0
	callback, err := (hostkey.Policy{KnownHostsPath: path, ConfirmChange: func(hostkey.Prompt) bool {
		asked++
		return true
	}}).Callback(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := callback(routerAddress, routerRemote, first); err != nil {
		t.Fatal(err)
	}
	assertCode(t, callback(routerAddress, routerRemote, second), device.CodeHostKeyMismatch)
	assertCode(t, callback(routerAddress, routerRemote, testPublicKey(t)), device.CodeHostKeyMismatch)
	if asked != 0 {
		t.Fatalf("asked %d times during rekeys", asked)
	}
}

// Only lines this tool writes (one plain host, then the key) are replaced; anything else is left to the person.
func TestPolicyDoesNotRewriteAnEntryItDidNotWrite(t *testing.T) {
	t.Parallel()

	old, presented := testPublicKey(t), testPublicKey(t)
	path := filepath.Join(t.TempDir(), "known_hosts")
	content := knownhosts.Line([]string{knownhosts.Normalize(routerAddress), "router.lan"}, old) + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	callback, err := (hostkey.Policy{KnownHostsPath: path, ConfirmChange: func(hostkey.Prompt) bool { return true }}).Callback(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = callback(routerAddress, routerRemote, presented)
	assertCode(t, err, device.CodeHostKeyMismatch)
	if !strings.Contains(err.Error(), "edit") {
		t.Fatalf("error = %v, want a pointer to editing known_hosts", err)
	}
	if after, _ := os.ReadFile(path); string(after) != content {
		t.Fatalf("known_hosts changed:\n%s", after)
	}
}
