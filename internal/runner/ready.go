package runner

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

const (
	pollInterval   = 250 * time.Millisecond
	attemptTimeout = 2 * time.Second
)

// Probe says how to tell a component is ready: an HTTP URL answering 200–399,
// or a TCP port on 127.0.0.1 accepting connections. URL wins when both are set;
// a zero Probe means ready at once.
type Probe struct {
	URL  string
	Port int
}

// WaitReady polls the probe every 250ms until it passes, timeout elapses or ctx
// is cancelled. A timeout is reported as "<target> not ready after <timeout>".
func WaitReady(ctx context.Context, pr Probe, timeout time.Duration) error {
	if pr == (Probe{}) {
		return nil
	}
	target, check := pr.URL, httpReady
	if pr.URL == "" {
		target, check = fmt.Sprintf("127.0.0.1:%d", pr.Port), tcpReady
	}

	deadline, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		if check(deadline, target) {
			return nil
		}
		select {
		case <-deadline.Done():
			if err := ctx.Err(); err != nil {
				return err
			}
			return fmt.Errorf("%s not ready after %s", target, timeout)
		case <-ticker.C:
		}
	}
}

// probeClient does not follow redirects: a redirect already proves the server
// is answering.
var probeClient = &http.Client{
	Timeout:       attemptTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func httpReady(ctx context.Context, url string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := probeClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode >= 200 && resp.StatusCode < 400
}

func tcpReady(ctx context.Context, addr string) bool {
	d := net.Dialer{Timeout: attemptTimeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
