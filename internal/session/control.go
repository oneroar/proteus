//go:build unix

package session

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"os"
	"slices"
	"time"
)

const (
	dialTimeout = 2 * time.Second
	ioTimeout   = 5 * time.Second
)

// Request is one control command: "status"; "restart" or "stop" with a
// Service; or "start" with Services. Setup forces the setup steps of what
// "start" and "restart" bring up to run even when unchanged.
type Request struct {
	Cmd, Service string
	Services     []string `json:",omitempty"`
	Setup        bool     `json:",omitempty"`
}

// Reply answers a Request. Services maps every service of the stack to
// "starting", "ready", "stopped", "exited (code N)", "external" or "absent".
// Failed names the infra and Proteus components that failed to start, under
// --keep-going or for a later start; they are absent whatever compose
// reports.
type Reply struct {
	Error    string            `json:"error,omitempty"`
	Services map[string]string `json:"services,omitempty"`
	Failed   []string          `json:"failed,omitempty"`
	Results  []StartResult     `json:"results,omitempty"`
}

// Call sends req to the session listening on socket. The error reports a
// failure to talk to the session; a refused command comes back in Reply.Error.
// A restart replies only once the service is ready again, and a start once
// every service it brings up has settled.
func Call(socket string, req Request) (Reply, error) {
	conn, err := net.DialTimeout("unix", socket, dialTimeout)
	if err != nil {
		return Reply{}, err
	}
	defer conn.Close()
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return Reply{}, err
	}
	var reply Reply
	if err := json.NewDecoder(conn).Decode(&reply); err != nil {
		return Reply{}, fmt.Errorf("read reply: %w", err)
	}
	return reply, nil
}

// serve listens on the control socket, replacing a stale socket file, and
// answers one request per connection until teardown closes the listener.
func (s *session) serve(ctx context.Context) error {
	sock := s.dir.Socket()
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return fmt.Errorf("control socket: %w", err)
	}
	s.ln = ln
	s.handlers.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			s.handlers.Go(func() { s.handle(ctx, conn) })
		}
	})
	return nil
}

func (s *session) handle(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(ioTimeout))
	var req Request
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return
	}
	reply := s.dispatch(ctx, req)
	_ = conn.SetWriteDeadline(time.Now().Add(ioTimeout))
	_ = json.NewEncoder(conn).Encode(reply)
}

func (s *session) dispatch(ctx context.Context, req Request) Reply {
	switch req.Cmd {
	case "status":
		s.mu.Lock()
		defer s.mu.Unlock()
		return Reply{Services: maps.Clone(s.status), Failed: slices.Clone(s.failed)}
	case "restart":
		if err := s.Restart(ctx, req.Service, req.Setup); err != nil {
			return Reply{Error: err.Error()}
		}
		return Reply{}
	case "start":
		results, err := s.Start(ctx, req.Services, req.Setup)
		if err != nil {
			return Reply{Error: err.Error()}
		}
		return Reply{Results: results}
	case "stop":
		if err := s.Stop(ctx, req.Service); err != nil {
			return Reply{Error: err.Error()}
		}
		return Reply{}
	default:
		return Reply{Error: fmt.Sprintf("unknown command %q", req.Cmd)}
	}
}
