package sshtransport_test

import (
	"net"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/sunerpy/router-tools/internal/secret"
	"github.com/sunerpy/router-tools/internal/transport/sshtransport"
)

// The shell reports the host key its first handshake verified, so an adapter can bind router-side key files to
// the key the person trusts.
func TestSSHReportsTheVerifiedHostKey(t *testing.T) {
	t.Parallel()

	server := startSSHServer(t, "root-password", nil)
	password, _ := secret.NewPassword("root-password")
	var seen ssh.PublicKey
	client, err := sshtransport.Dial(t.Context(), sshtransport.Config{
		Host: server.host(), Port: server.port(), Password: password,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			seen = key
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	defer func() { _ = client.Close() }()
	if seen == nil || client.HostKeyFingerprint() != ssh.FingerprintSHA256(seen) {
		t.Fatalf("HostKeyFingerprint() = %q, want %q", client.HostKeyFingerprint(), ssh.FingerprintSHA256(seen))
	}
}
