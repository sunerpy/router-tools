package rd08v1196

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sunerpy/router-tools/internal/app"
	"github.com/sunerpy/router-tools/internal/device"
	"github.com/sunerpy/router-tools/internal/safety/hostkey"
	"github.com/sunerpy/router-tools/internal/secret"
	"github.com/sunerpy/router-tools/internal/transport/shell"
)

type fakeWebSession struct {
	commands        []string
	added           []string
	deleted         []string
	failAddAt       int
	addErr          error
	deleteErr       error
	deleteErrAt     int
	deleteErrRepeat bool
	addCalls        int
	deleteCalls     int
}

func (s *fakeWebSession) AddMACRule(_ context.Context, mac, command string) error {
	s.added = append(s.added, mac)
	s.commands = append(s.commands, command)
	index := s.addCalls
	s.addCalls++
	if s.addErr != nil && (s.failAddAt == index || s.failAddAt == -1) {
		return s.addErr
	}
	return nil
}

func (s *fakeWebSession) DeleteMACRule(_ context.Context, mac string) error {
	s.deleted = append(s.deleted, mac)
	index := s.deleteCalls
	s.deleteCalls++
	if s.deleteErr != nil && (s.deleteErrAt == index || s.deleteErrAt == -1 || (s.deleteErrRepeat && index == s.deleteErrAt+1)) {
		return s.deleteErr
	}
	return nil
}
func (s *fakeWebSession) Close() {}

func TestEnableSSHFixedSequenceAndCleanup(t *testing.T) {
	t.Parallel()

	web := &fakeWebSession{failAddAt: -1, deleteErrAt: -1}
	prober, calls := newEnableTestProber(web, false)
	password, _ := secret.NewPassword("admin")
	rootPassword, _ := secret.NewPassword("root-pass")
	result, err := prober.EnableSSH(t.Context(), device.DefaultTarget(), password, rootPassword, hostkey.Policy{})
	if err != nil {
		t.Fatalf("EnableSSH() error = %v", err)
	}
	if len(web.commands) != 3 {
		t.Fatalf("commands = %v", web.commands)
	}
	if web.commands[0] != "nvram set ssh_en=1 && nvram set telnet_en=1 && nvram commit" {
		t.Fatalf("step 1 = %q", web.commands[0])
	}
	if web.commands[1] != `sed -i "s/channel=.*/channel=\"debug\"/g" /etc/init.d/dropbear && /etc/init.d/dropbear start` {
		t.Fatalf("step 2 = %q", web.commands[1])
	}
	plain := "root-pass\nroot-pass\n"
	wantStep3 := "printf '%s' '" + base64.StdEncoding.EncodeToString([]byte(plain)) + "' | base64 -d | passwd root"
	if web.commands[2] != wantStep3 {
		t.Fatalf("step 3 = %q, want %q", web.commands[2], wantStep3)
	}
	if len(result.AttemptedMACs) != 3 || len(web.deleted) != 3 || !result.SSHVerified || result.Status != app.StatusSucceeded {
		t.Fatalf("result = %+v, deleted = %v", result, web.deleted)
	}
	if *calls < 2 {
		t.Fatalf("SSH calls = %d, want precheck and final verification", *calls)
	}
	encoded, _ := json.Marshal(result)
	if strings.Contains(string(encoded), "root-pass") || strings.Contains(string(encoded), base64.StdEncoding.EncodeToString([]byte(plain))) {
		t.Fatalf("result contains password material: %s", encoded)
	}
}

func TestEnableSSHFailureCleansOnlyAttemptedMACs(t *testing.T) {
	t.Parallel()

	web := &fakeWebSession{failAddAt: 1, addErr: &device.Error{Code: device.CodeRemoteAPIRejected}, deleteErrAt: -1}
	prober, _ := newEnableTestProber(web, false)
	password, _ := secret.NewPassword("admin")
	rootPassword, _ := secret.NewPassword("root")
	result, err := prober.EnableSSH(t.Context(), device.DefaultTarget(), password, rootPassword, hostkey.Policy{})
	assertEnableCode(t, err, device.CodeRemoteAPIRejected)
	if len(web.commands) != 2 || len(web.deleted) != 2 || result.AcceptedSteps != 1 || result.Status != app.StatusPartial {
		t.Fatalf("result = %+v, commands = %d, deleted = %d", result, len(web.commands), len(web.deleted))
	}
}

func TestEnableSSHDoesNotRetryUnknownAdd(t *testing.T) {
	t.Parallel()

	web := &fakeWebSession{failAddAt: 0, addErr: &device.Error{Code: device.CodeRemoteResultUnknown}, deleteErrAt: -1}
	prober, calls := newEnableTestProber(web, false)
	unreachableSSH(prober, calls)
	password, _ := secret.NewPassword("admin")
	rootPassword, _ := secret.NewPassword("root")
	result, err := prober.EnableSSH(t.Context(), device.DefaultTarget(), password, rootPassword, hostkey.Policy{})
	assertEnableCode(t, err, device.CodeRemoteResultUnknown)
	if web.addCalls != 1 || result.Status != app.StatusUnknown || len(web.deleted) != 1 {
		t.Fatalf("result = %+v, add calls = %d, deleted = %d", result, web.addCalls, len(web.deleted))
	}
}

// A MAC add whose answer was lost (spec §8.2 item 6) is never sent again, but the router may have run it: the run
// still removes every attempted rule and then checks SSH as after the last command (spec §11.4). A verified root
// login with the new root password is the success condition, so the run succeeds; steps after the lost answer
// are not sent.
func TestEnableSSHVerifiesTheRouterAfterALostAddAnswer(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		lostStep int
	}{
		{name: "step 2, before the root password command", lostStep: 2},
		{name: "step 3, the root password command", lostStep: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			web := &fakeWebSession{failAddAt: tc.lostStep - 1, addErr: lostAddAnswer(), deleteErrAt: -1}
			prober, calls := newEnableTestProber(web, false)
			password, _ := secret.NewPassword("admin")
			rootPassword, _ := secret.NewPassword("root-pass")
			result, err := prober.EnableSSH(t.Context(), device.DefaultTarget(), password, rootPassword, hostkey.Policy{})
			if err != nil {
				t.Fatalf("EnableSSH() error = %v, result = %+v", err, result)
			}
			if result.Status != app.StatusSucceeded || !result.SSHVerified || result.Outcome != "" {
				t.Fatalf("result = %+v", result)
			}
			if web.addCalls != tc.lostStep || result.AcceptedSteps != tc.lostStep-1 || len(result.AttemptedMACs) != tc.lostStep {
				t.Fatalf("add calls = %d, result = %+v; the lost step was sent again or a later step was sent", web.addCalls, result)
			}
			if len(web.deleted) != tc.lostStep || len(result.Cleanup) != tc.lostStep || *calls != 2 {
				t.Fatalf("deleted = %v, cleanup = %+v, SSH dials = %d", web.deleted, result.Cleanup, *calls)
			}
			want := fmt.Sprintf("the router did not answer enable step %d of 3", tc.lostStep)
			lost := 0
			for _, warning := range result.Warnings {
				if strings.Contains(warning, want) {
					lost++
				}
			}
			if lost != 1 {
				t.Fatalf("warnings = %q, want one containing %q", result.Warnings, want)
			}
		})
	}
}

// Without a verified root login the lost answer stays the primary error and the run stays unknown, after the
// same three checks as the normal flow.
func TestEnableSSHLostAddAnswerWithoutVerifiedLoginStaysUnknown(t *testing.T) {
	t.Parallel()

	web := &fakeWebSession{failAddAt: 1, addErr: lostAddAnswer(), deleteErrAt: -1}
	prober, calls := newEnableTestProber(web, false)
	unreachableSSH(prober, calls)
	password, _ := secret.NewPassword("admin")
	rootPassword, _ := secret.NewPassword("root-pass")
	result, err := prober.EnableSSH(t.Context(), device.DefaultTarget(), password, rootPassword, hostkey.Policy{})
	assertEnableCode(t, err, device.CodeRemoteResultUnknown)
	if !strings.Contains(err.Error(), "step 2 of 3") {
		t.Fatalf("error = %v, want the step whose answer was lost", err)
	}
	if result.Status != app.StatusUnknown || result.SSHVerified || web.addCalls != 2 || len(web.deleted) != 2 || *calls != 4 {
		t.Fatalf("result = %+v, add calls = %d, deleted = %d, SSH dials = %d", result, web.addCalls, len(web.deleted), *calls)
	}
}

// A verified login after a lost answer does not hide a rule that could not be removed.
func TestEnableSSHLostAddAnswerWithCleanupFailureIsPartial(t *testing.T) {
	t.Parallel()

	web := &fakeWebSession{
		failAddAt: 2, addErr: lostAddAnswer(),
		deleteErrAt: 2, deleteErrRepeat: true, deleteErr: &device.Error{Code: device.CodeRemoteResultUnknown},
	}
	prober, _ := newEnableTestProber(web, false)
	password, _ := secret.NewPassword("admin")
	rootPassword, _ := secret.NewPassword("root-pass")
	result, err := prober.EnableSSH(t.Context(), device.DefaultTarget(), password, rootPassword, hostkey.Policy{})
	assertEnableCode(t, err, device.CodeMACCleanupFailed)
	if result.Status != app.StatusPartial || !result.SSHVerified || len(result.Cleanup) != 3 || result.Cleanup[2].Success {
		t.Fatalf("result = %+v", result)
	}
}

// A run canceled while an add was waiting for its answer stops there: the rules are removed, the SSH checks are
// skipped (spec §16.5), and the run stays unknown with CANCELED.
func TestEnableSSHCanceledDuringAnAddSkipsTheChecks(t *testing.T) {
	t.Parallel()

	web := &cancelingWebSession{fakeWebSession: fakeWebSession{failAddAt: -1, deleteErrAt: -1}, cancelDuringAdd: true}
	prober, calls := newEnableTestProber(&web.fakeWebSession, false)
	ctx, cancel := context.WithCancel(t.Context())
	web.cancel = cancel
	prober.webLogin = func(context.Context, device.Target, secret.Password) (WebSession, error) { return web, nil }
	password, _ := secret.NewPassword("admin")
	rootPassword, _ := secret.NewPassword("root-pass")
	result, err := prober.EnableSSH(ctx, device.DefaultTarget(), password, rootPassword, hostkey.Policy{})
	assertEnableCode(t, err, device.CodeCanceled)
	if result.Status != app.StatusUnknown || web.addCalls != 1 || *calls != 1 || len(result.Cleanup) != 1 || !result.Cleanup[0].Success {
		t.Fatalf("result = %+v, add calls = %d, SSH dials = %d", result, web.addCalls, *calls)
	}
}

func TestEnableSSHRootSuccessWithCleanupFailureIsPartial(t *testing.T) {
	t.Parallel()

	web := &fakeWebSession{failAddAt: -1, deleteErrAt: 1, deleteErrRepeat: true, deleteErr: &device.Error{Code: device.CodeRemoteResultUnknown}}
	prober, _ := newEnableTestProber(web, false)
	password, _ := secret.NewPassword("admin")
	rootPassword, _ := secret.NewPassword("root")
	result, err := prober.EnableSSH(t.Context(), device.DefaultTarget(), password, rootPassword, hostkey.Policy{})
	assertEnableCode(t, err, device.CodeMACCleanupFailed)
	if !result.SSHVerified || result.Status != app.StatusPartial || len(result.Cleanup) != 3 {
		t.Fatalf("result = %+v", result)
	}
	if web.deleteCalls != 4 {
		t.Fatalf("delete calls = %d, want one retry for the failed delete", web.deleteCalls)
	}
}

func TestEnableSSHAlreadyVerifiedDoesNotWrite(t *testing.T) {
	t.Parallel()

	web := &fakeWebSession{failAddAt: -1, deleteErrAt: -1}
	prober, _ := newEnableTestProber(web, true)
	password, _ := secret.NewPassword("admin")
	rootPassword, _ := secret.NewPassword("root")
	result, err := prober.EnableSSH(t.Context(), device.DefaultTarget(), password, rootPassword, hostkey.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != app.OutcomeAlreadyVerified || web.addCalls != 0 || web.deleteCalls != 0 {
		t.Fatalf("result = %+v, writes = %d/%d", result, web.addCalls, web.deleteCalls)
	}
}

// A run canceled before its first write (for example while the user decides about the router's SSH key in the
// pre-check) ends failed and CANCELED without touching the router, so it leaves no blocking outcome.
func TestEnableSSHCanceledBeforeTheFirstWriteDoesNotWrite(t *testing.T) {
	t.Parallel()

	for name, dialErr := range map[string]error{
		"host-key decision canceled": device.WrapError(device.CodeCanceled, "operation canceled", context.Canceled),
		"other pre-check failure":    &device.Error{Code: device.CodeSSHAuthFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			web := &fakeWebSession{failAddAt: -1, deleteErrAt: -1}
			prober, _ := newEnableTestProber(web, false)
			ctx, cancel := context.WithCancel(t.Context())
			prober.sshDial = func(context.Context, device.Target, secret.Password, hostkey.Policy) (shell.Shell, error) {
				cancel()
				return nil, dialErr
			}
			password, _ := secret.NewPassword("admin")
			rootPassword, _ := secret.NewPassword("root-pass")
			result, err := prober.EnableSSH(ctx, device.DefaultTarget(), password, rootPassword, hostkey.Policy{})
			assertEnableCode(t, err, device.CodeCanceled)
			if web.addCalls != 0 || web.deleteCalls != 0 || len(result.AttemptedMACs) != 0 || result.Status != app.StatusFailed {
				t.Fatalf("result = %+v, writes = %d/%d", result, web.addCalls, web.deleteCalls)
			}
			// Nothing was checked or continued: no warning says otherwise.
			if len(result.Warnings) != 0 {
				t.Fatalf("warnings = %q", result.Warnings)
			}
		})
	}
}

// A cancellation between two MAC commands stops before the next write is attempted.
func TestEnableSSHCanceledBetweenWritesStopsThere(t *testing.T) {
	t.Parallel()

	web := &cancelingWebSession{fakeWebSession: fakeWebSession{failAddAt: -1, deleteErrAt: -1}}
	prober, _ := newEnableTestProber(&web.fakeWebSession, false)
	ctx, cancel := context.WithCancel(t.Context())
	web.cancel = cancel
	prober.webLogin = func(context.Context, device.Target, secret.Password) (WebSession, error) { return web, nil }
	password, _ := secret.NewPassword("admin")
	rootPassword, _ := secret.NewPassword("root-pass")
	result, err := prober.EnableSSH(ctx, device.DefaultTarget(), password, rootPassword, hostkey.Policy{})
	assertEnableCode(t, err, device.CodeCanceled)
	if web.addCalls != 1 || len(result.AttemptedMACs) != 1 || result.AcceptedSteps != 1 || result.Status != app.StatusPartial {
		t.Fatalf("result = %+v, adds = %d", result, web.addCalls)
	}
	// Spec §16.5: the temporary rule is still removed after the cancellation, bounded by the request timeouts.
	if web.deleteCalls != 1 || web.canceledDeletes != 0 || len(result.Cleanup) != 1 || !result.Cleanup[0].Success {
		t.Fatalf("cleanup = %+v, deletes = %d (%d with a canceled context)", result.Cleanup, web.deleteCalls, web.canceledDeletes)
	}
}

// A cancellation after the last command was accepted skips the final SSH checks (spec §16.5: stop the following
// steps) and keeps partial, since the commands reached the router.
func TestEnableSSHCanceledAfterTheWritesSkipsTheFinalCheck(t *testing.T) {
	t.Parallel()

	web := &fakeWebSession{failAddAt: -1, deleteErrAt: -1}
	prober, calls := newEnableTestProber(web, false)
	ctx, cancel := context.WithCancel(t.Context())
	prober.sleep = func(time.Duration) { cancel() } // the fixed wait after the last command
	password, _ := secret.NewPassword("admin")
	rootPassword, _ := secret.NewPassword("root-pass")
	result, err := prober.EnableSSH(ctx, device.DefaultTarget(), password, rootPassword, hostkey.Policy{})
	assertEnableCode(t, err, device.CodeCanceled)
	if result.Status != app.StatusPartial || result.AcceptedSteps != 3 || *calls != 1 || len(result.Cleanup) != 3 {
		t.Fatalf("result = %+v, SSH dials = %d", result, *calls)
	}
}

// cancelingWebSession cancels the run once its first MAC command was accepted and fails like the Web client
// when it is used with a canceled context.
type cancelingWebSession struct {
	fakeWebSession
	cancel          context.CancelFunc
	canceledDeletes int
	// cancelDuringAdd cancels while the first add waits for its answer, which the Web client then reports lost.
	cancelDuringAdd bool
}

func (s *cancelingWebSession) AddMACRule(ctx context.Context, mac, command string) error {
	if ctx.Err() != nil {
		return &device.Error{Code: device.CodeRemoteResultUnknown, Message: "MAC add result is unknown"}
	}
	err := s.fakeWebSession.AddMACRule(ctx, mac, command)
	s.cancel()
	if s.cancelDuringAdd {
		return device.WrapError(device.CodeRemoteResultUnknown, "MAC add was canceled before the router answered", ctx.Err())
	}
	return err
}

func (s *cancelingWebSession) DeleteMACRule(ctx context.Context, mac string) error {
	if ctx.Err() != nil {
		s.canceledDeletes++
		s.deleteCalls++
		return &device.Error{Code: device.CodeRemoteResultUnknown, Message: "MAC delete result is unknown"}
	}
	return s.fakeWebSession.DeleteMACRule(ctx, mac)
}

func newEnableTestProber(web *fakeWebSession, already bool) (*Prober, *int) {
	prober := NewProber(nil)
	prober.webLogin = func(context.Context, device.Target, secret.Password) (WebSession, error) { return web, nil }
	prober.macGenerator = func() ([3]string, error) {
		return [3]string{"0A:11:22:33:44:10", "0A:11:22:33:44:11", "0A:11:22:33:44:12"}, nil
	}
	prober.sleep = func(time.Duration) {}
	calls := new(int)
	prober.sshDial = func(context.Context, device.Target, secret.Password, hostkey.Policy) (shell.Shell, error) {
		*calls++
		if *calls == 1 && !already {
			return nil, &device.Error{Code: device.CodeSSHAuthFailed}
		}
		return &rootFakeShell{uid: "0\n", bootID: "00000000-0000-0000-0000-000000000001\n"}, nil
	}
	return prober, calls
}

// lostAddAnswer is the Web client's error for an add request that got no answer.
func lostAddAnswer() error {
	return device.WrapError(device.CodeRemoteResultUnknown, "MAC add got no answer within 20s", context.DeadlineExceeded)
}

// unreachableSSH makes every SSH dial after the pre-check fail, as when Dropbear did not start.
func unreachableSSH(prober *Prober, calls *int) {
	prober.sshDial = func(context.Context, device.Target, secret.Password, hostkey.Policy) (shell.Shell, error) {
		*calls++
		return nil, &device.Error{Code: device.CodeSSHUnreachable}
	}
}

func assertEnableCode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %s", want)
	}
	var deviceErr *device.Error
	if !errors.As(err, &deviceErr) || deviceErr.Code != want {
		t.Fatalf("error = %T %v, want %s", err, err, want)
	}
}
