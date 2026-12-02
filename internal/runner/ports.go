package runner

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"os/exec"
	"sort"
	"strconv"
	"time"
)

const (
	lsofTimeout = 2 * time.Second
	dialTimeout = 200 * time.Millisecond
)

// Busy is a component port something else already holds. PID is 0 when the
// holder could not be found.
type Busy struct {
	Component string
	Port, PID int
}

// CheckPorts reports, ordered by component, every port already in use. Port 0
// means none and is skipped. The holder's PID is looked up with lsof, best
// effort.
func CheckPorts(ports map[string]int) []Busy {
	names := make([]string, 0, len(ports))
	for name := range ports {
		names = append(names, name)
	}
	sort.Strings(names)

	var busy []Busy
	for _, name := range names {
		port := ports[name]
		if port == 0 || !portInUse(port) {
			continue
		}
		busy = append(busy, Busy{Component: name, Port: port, PID: listenerPID(port)})
	}
	return busy
}

// portInUse reports whether something holds the port on loopback. Listening on
// 127.0.0.1 alone is not enough: on macOS that bind succeeds while another
// socket holds the wildcard address, so loopback is also dialled. The wildcard
// is never bound, which would raise the macOS firewall prompt.
func portInUse(port int) bool {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return true
	}
	_ = ln.Close()
	for _, host := range []string{"127.0.0.1", "::1"} {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), dialTimeout)
		if err == nil {
			_ = conn.Close()
			return true
		}
	}
	return false
}

func listenerPID(port int) int {
	ctx, cancel := context.WithTimeout(context.Background(), lsofTimeout)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "lsof", "-nP", fmt.Sprintf("-iTCP:%d", port), "-sTCP:LISTEN", "-t").Output()
	sc := bufio.NewScanner(bytes.NewReader(out))
	if !sc.Scan() {
		return 0
	}
	pid, err := strconv.Atoi(sc.Text())
	if err != nil {
		return 0
	}
	return pid
}
