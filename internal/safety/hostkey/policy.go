// Package hostkey implements SSH host-key pinning and TOFU persistence.
package hostkey

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/sunerpy/router-tools/internal/device"
)

// Prompt contains only public host-key evidence.
type Prompt struct {
	Address     string
	Algorithm   string
	Fingerprint string
	// Previous holds the SHA-256 fingerprints stored for Address when its key changed; it is empty for an
	// unknown key.
	Previous []string
}

// ConfirmFunc decides whether a previously unknown public key may be stored, or, for ConfirmChange, whether a
// changed key may replace the stored ones.
type ConfirmFunc func(prompt Prompt) bool

// Policy defines fail-closed host-key verification.
type Policy struct {
	KnownHostsPath string
	PinSHA256      string
	AcceptNew      bool
	Confirm        ConfirmFunc
	// ConfirmChange asks a person whether a changed key replaces the stored keys of its address (spec §9.3 item
	// 2). Without it a changed key is refused; AcceptNew never applies to a changed key.
	ConfirmChange ConfirmFunc
}

// Callback prepares known_hosts with restrictive permissions and returns an SSH callback.
func (p Policy) Callback(_ context.Context) (ssh.HostKeyCallback, error) {
	if p.KnownHostsPath == "" {
		return nil, fmt.Errorf("known_hosts path is required")
	}
	if err := os.MkdirAll(filepath.Dir(p.KnownHostsPath), 0o700); err != nil {
		return nil, fmt.Errorf("create known_hosts directory: %w", err)
	}
	file, err := os.OpenFile(p.KnownHostsPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create known_hosts: %w", err)
	}
	_ = file.Close()
	if err := os.Chmod(p.KnownHostsPath, 0o600); err != nil {
		return nil, fmt.Errorf("secure known_hosts: %w", err)
	}
	trusted, err := knownhosts.New(p.KnownHostsPath)
	if err != nil {
		return nil, fmt.Errorf("load known_hosts: %w", err)
	}
	// knownhosts.New read the file once, but every key exchange on the connection calls the callback again:
	// remember the key verified first, so a rekey neither asks nor stores a line, and any other key later on the
	// connection is refused (spec §9.3 item 8).
	var mu sync.Mutex
	verified := map[string]ssh.PublicKey{}

	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		fingerprint := ssh.FingerprintSHA256(key)
		if p.PinSHA256 != "" {
			if fingerprint != p.PinSHA256 {
				return &device.Error{Code: device.CodeHostKeyMismatch, Message: "SSH host key does not match the pinned fingerprint"}
			}
			return nil
		}
		host := knownhosts.Normalize(hostname)
		mu.Lock()
		earlier, seen := verified[host]
		mu.Unlock()
		if seen {
			if bytes.Equal(earlier.Marshal(), key.Marshal()) {
				return nil
			}
			return changedKey([]string{ssh.FingerprintSHA256(earlier)}, fingerprint, "refusing a different key on the same connection")
		}
		remember := func() {
			mu.Lock()
			verified[host] = key
			mu.Unlock()
		}
		err := trusted(hostname, remote, key)
		if err == nil {
			remember()
			return nil
		}
		var keyError *knownhosts.KeyError
		if !errors.As(err, &keyError) {
			return &device.Error{Code: device.CodeSSHHostKeyRejected, Message: "SSH host key validation failed"}
		}
		if len(keyError.Want) != 0 {
			previous := make([]string, 0, len(keyError.Want))
			for _, stored := range keyError.Want {
				previous = append(previous, ssh.FingerprintSHA256(stored.Key))
			}
			if p.ConfirmChange == nil {
				return changedKey(previous, fingerprint, "refusing to replace the stored key")
			}
			// Nobody is asked a question whose yes could not be carried out.
			if !replaceable(p.KnownHostsPath, host, keyError.Want) {
				return changedKey(previous, fingerprint, "its known_hosts entry was not written by this tool; edit known_hosts to replace it")
			}
			prompt := Prompt{Address: hostname, Algorithm: key.Type(), Fingerprint: fingerprint, Previous: previous}
			if !p.ConfirmChange(prompt) {
				return changedKey(previous, fingerprint, "refusing to replace the stored key")
			}
			if err := replaceKey(p.KnownHostsPath, hostname, remote, host, keyError.Want, key); err != nil {
				if errors.Is(err, errStillTrusted) {
					return changedKey(previous, fingerprint, "known_hosts would still trust a stored key; edit known_hosts to replace it")
				}
				return err
			}
			remember()
			return nil
		}
		allowed := p.AcceptNew
		if !allowed && p.Confirm != nil {
			allowed = p.Confirm(Prompt{Address: hostname, Algorithm: key.Type(), Fingerprint: fingerprint})
		}
		if !allowed {
			return &device.Error{Code: device.CodeSSHHostKeyRejected, Message: "unknown SSH host key was not accepted"}
		}
		if err := appendKey(p.KnownHostsPath, hostname, key); err != nil {
			return fmt.Errorf("store SSH host key: %w", err)
		}
		remember()
		return nil
	}, nil
}

// changedKey names both fingerprints, which are public, so a person can compare them (spec §9.3 item 2).
func changedKey(previous []string, presented, action string) error {
	return &device.Error{Code: device.CodeHostKeyMismatch, Message: fmt.Sprintf(
		"SSH host key changed (stored %s, presented %s); %s", strings.Join(previous, ", "), presented, action,
	)}
}

// replaceable reports whether every stored entry that matched host is a line this tool writes: the plain
// normalized host, then the key. A hashed name, several hosts, a pattern or a marker line is left to the person,
// because removing it would keep an old key trusted or drop another host's entry.
func replaceable(path, host string, stale []knownhosts.KnownKey) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	lines := strings.SplitAfter(string(data), "\n")
	for _, known := range stale {
		if known.Filename != path || known.Line < 1 || known.Line > len(lines) {
			return false
		}
		fields := strings.Fields(lines[known.Line-1])
		if len(fields) < 3 || fields[0] != host || fields[1] != known.Key.Type() {
			return false
		}
	}
	return true
}

var errStillTrusted = errors.New("known_hosts still trusts a replaced key")

// replaceKey reads known_hosts again after the person's answer (another process may have added lines while the
// question was open), drops every plain line of host, appends the new key, and renames the result into place only
// after knownhosts itself trusts the new key and none of the replaced ones.
func replaceKey(path, hostname string, remote net.Addr, host string, stale []knownhosts.KnownKey, key ssh.PublicKey) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read known_hosts: %w", err)
	}
	var content strings.Builder
	for _, line := range strings.SplitAfter(string(data), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == host {
			continue
		}
		content.WriteString(line)
	}
	if content.Len() > 0 && !strings.HasSuffix(content.String(), "\n") {
		content.WriteString("\n")
	}
	content.WriteString(knownhosts.Line([]string{host}, key) + "\n")
	return writeAtomically(path, []byte(content.String()), func(candidate string) error {
		check, err := knownhosts.New(candidate)
		if err != nil {
			return fmt.Errorf("check replaced known_hosts: %w", err)
		}
		if check(hostname, remote, key) != nil {
			return errStillTrusted
		}
		for _, known := range stale {
			if check(hostname, remote, known.Key) == nil {
				return errStillTrusted
			}
		}
		return nil
	})
}

// writeAtomically writes data to a 0600 temporary file next to path, lets check inspect it, and renames it into
// place only when check returns nil.
func writeAtomically(path string, data []byte, check func(string) error) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".known_hosts-*")
	if err != nil {
		return fmt.Errorf("replace SSH host key: %w", err)
	}
	tempPath := temp.Name()
	defer func() { _ = os.Remove(tempPath) }()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return fmt.Errorf("replace SSH host key: %w", err)
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("replace SSH host key: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("replace SSH host key: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("replace SSH host key: %w", err)
	}
	if err := check(tempPath); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("replace SSH host key: %w", err)
	}
	return nil
}

func appendKey(path, hostname string, key ssh.PublicKey) error {
	line := knownhosts.Line([]string{knownhosts.Normalize(hostname)}, key)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.WriteString(line + "\n"); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
