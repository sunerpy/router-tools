package cli_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sunerpy/router-tools/internal/app"
	"github.com/sunerpy/router-tools/internal/safety/hostkey"
)

// changedKeyVerifyService meets a changed host key during verify and records the terminal's decision.
type changedKeyVerifyService struct {
	fakeVerifyService
	offered  bool
	accepted bool
}

func (s *changedKeyVerifyService) Verify(ctx context.Context, request app.VerifyRequest, events app.EventSink) (app.VerifyReport, error) {
	if change := request.HostKeyPolicy.ConfirmChange; change != nil {
		s.offered = true
		s.accepted = change(hostkey.Prompt{Address: "192.168.31.1:22", Algorithm: "ssh-rsa", Fingerprint: "SHA256:new", Previous: []string{"SHA256:old"}})
	}
	return s.fakeVerifyService.Verify(ctx, request, events)
}

// Spec §9.3 item 2: the terminal shows both fingerprints and replaces the stored key only on an explicit yes;
// --non-interactive never replaces it.
func TestCLIAsksBeforeReplacingAChangedHostKey(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		input    string
		args     []string
		offered  bool
		accepted bool
	}{
		"yes":             {input: "root\nyes\n", args: []string{"--root-password-stdin", "verify"}, offered: true, accepted: true},
		"no":              {input: "root\nno\n", args: []string{"--root-password-stdin", "verify"}, offered: true},
		"non-interactive": {input: "root\n", args: []string{"--non-interactive", "--root-password-stdin", "verify"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service := &changedKeyVerifyService{fakeVerifyService: fakeVerifyService{report: app.VerifyReport{SchemaVersion: 1, Operation: "verify", Status: app.StatusSucceeded}}}
			_, _, stderr := executeWithInput(t, service, tc.input, tc.args...)
			if service.offered != tc.offered || service.accepted != tc.accepted {
				t.Fatalf("offered = %t, accepted = %t; stderr = %s", service.offered, service.accepted, stderr)
			}
			if tc.offered && (!strings.Contains(stderr, "SSH host key of 192.168.31.1:22 has changed") ||
				!strings.Contains(stderr, "Stored: SHA256:old") || !strings.Contains(stderr, "Presented: ssh-rsa SHA256:new")) {
				t.Fatalf("stderr = %s", stderr)
			}
		})
	}
}
