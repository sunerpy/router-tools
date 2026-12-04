package routerweb

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sunerpy/router-tools/internal/device"
)

// Spec §7.1 item 5 gives every request its own total time limit: 5 s for pages, init_info and login, 20 s for a
// MAC add and 8 s for a MAC delete. A router that needs longer than 5 s to answer a MAC add (it runs the injected
// command before it replies) must still be waited for, or a command that ran is reported as unknown.
func TestRequestTimeLimitsFollowTheSpec(t *testing.T) {
	t.Parallel()

	const mac = "0A:11:22:33:44:10"
	cases := []struct {
		name  string
		delay time.Duration
		call  func(context.Context, *Session) error
		// limit is the time the call may wait; zero means the answer must arrive.
		limit time.Duration
		code  string
		// message must appear in the error, which never quotes the request URL.
		message string
	}{
		{name: "MAC add answered after 19 s", delay: 19 * time.Second, call: func(ctx context.Context, s *Session) error {
			return s.AddMACRule(ctx, mac, "true")
		}},
		{name: "MAC add unanswered for 20 s", delay: 21 * time.Second, limit: 20 * time.Second, code: device.CodeRemoteResultUnknown, message: "MAC add got no answer within 20s", call: func(ctx context.Context, s *Session) error {
			return s.AddMACRule(ctx, mac, "true")
		}},
		{name: "MAC delete answered after 7 s", delay: 7 * time.Second, call: func(ctx context.Context, s *Session) error {
			return s.DeleteMACRule(ctx, mac)
		}},
		{name: "MAC delete unanswered for 8 s", delay: 9 * time.Second, limit: 8 * time.Second, code: device.CodeRemoteResultUnknown, message: "MAC delete got no answer within 8s", call: func(ctx context.Context, s *Session) error {
			return s.DeleteMACRule(ctx, mac)
		}},
		{name: "login page unanswered for 5 s", delay: 6 * time.Second, limit: 5 * time.Second, call: func(ctx context.Context, s *Session) error {
			_, err := s.client.LoginPage(ctx)
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				client, stop := delayedRouter(t, tc.delay)
				defer stop()
				session := &Session{client: client, stok: "token"}
				start := time.Now()
				err := tc.call(t.Context(), session)
				waited := time.Since(start)
				if tc.limit == 0 {
					if err != nil {
						t.Fatalf("error = %v after %s, want the answer sent after %s", err, waited, tc.delay)
					}
					return
				}
				if err == nil || waited != tc.limit {
					t.Fatalf("error = %v after %s, want a timeout after exactly %s", err, waited, tc.limit)
				}
				var deviceErr *device.Error
				if tc.code != "" && (!errors.As(err, &deviceErr) || deviceErr.Code != tc.code) {
					t.Fatalf("error = %T %v, want %s", err, err, tc.code)
				}
				if !strings.Contains(err.Error(), tc.message) || strings.Contains(err.Error(), "token") {
					t.Fatalf("error = %v, want %q and no stok", err, tc.message)
				}
			})
		})
	}
}

// delayedRouter serves every request over in-memory connections and answers after delay, so a synctest bubble
// can measure the client's time limits without waiting for them.
func delayedRouter(t *testing.T, delay time.Duration) (*Client, func()) {
	t.Helper()
	listener := &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
	quit := make(chan struct{})
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Reading the body lets the server notice a client that gives up and cancel r.Context().
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			case <-quit:
				return
			}
			if r.URL.Path == "/cgi-bin/luci/web" {
				_, _ = w.Write([]byte("var deviceId='DEVICE'; {key:'test-key',}"))
				return
			}
			_, _ = w.Write([]byte(`{"code":0}`))
		}),
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = server.Serve(listener)
	}()
	client, err := NewClient("http://192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{DialContext: listener.dial}
	client.http.Transport = transport
	return client, func() {
		close(quit)
		transport.CloseIdleConnections()
		_ = server.Close()
		<-served
	}
}

type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	serverSide, clientSide := net.Pipe()
	select {
	case l.conns <- serverSide:
		return clientSide, nil
	case <-l.done:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }
