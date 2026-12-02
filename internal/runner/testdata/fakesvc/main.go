// Command fakesvc is a stand-in host service for the runner tests.
//
// It prints what it is told to, optionally listens on a port and spawns a
// child copy of itself, then either blocks forever (when it listens, has a
// child or ignores SIGTERM) or exits with the -exit code.
package main

import (
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	listen := flag.String("listen", "", "address to listen on; \":port\" means 127.0.0.1:port")
	readyAfter := flag.Duration("ready-after", 0, "delay before listening")
	printLines := flag.String("print", "", "comma-separated lines to print")
	partial := flag.String("partial", "", "text to print without a trailing newline")
	long := flag.Int("long", 0, "print one line of this many bytes")
	exitCode := flag.Int("exit", 0, "exit code when not blocking")
	ignoreTerm := flag.Bool("ignore-term", false, "ignore SIGTERM")
	child := flag.Bool("child", false, "spawn a copy of this program listening on -child-port")
	childPort := flag.Int("child-port", 0, "port for the child to listen on")
	childIgnoreTerm := flag.Bool("child-ignore-term", false, "make the child ignore SIGTERM")
	termDelay := flag.Duration("term-delay", 0, "on SIGTERM, wait this long, print \"term handled\" and exit")
	childTermDelay := flag.Duration("child-term-delay", 0, "-term-delay for the child")
	flag.Parse()

	if *ignoreTerm {
		signal.Ignore(syscall.SIGTERM)
	}
	if *termDelay > 0 {
		handleTerm(*termDelay)
	}
	if *printLines != "" {
		for _, line := range strings.Split(*printLines, ",") {
			fmt.Println(line)
		}
	}
	if *partial != "" {
		fmt.Print(*partial)
	}
	if *long > 0 {
		fmt.Println(strings.Repeat("x", *long))
	}
	if *child {
		spawnChild(*childPort, *childIgnoreTerm, *childTermDelay)
	}
	if *listen != "" {
		time.Sleep(*readyAfter)
		serve(*listen)
	}
	for *listen != "" || *child || *ignoreTerm {
		time.Sleep(time.Hour)
	}
	os.Exit(*exitCode)
}

func handleTerm(delay time.Duration) {
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	go func() {
		<-term
		time.Sleep(delay)
		fmt.Println("term handled")
		os.Exit(0)
	}()
}

func spawnChild(port int, ignoreTerm bool, termDelay time.Duration) {
	self, err := os.Executable()
	if err != nil {
		fail(err)
	}
	args := []string{"-listen", ":" + strconv.Itoa(port)}
	if ignoreTerm {
		args = append(args, "-ignore-term")
	}
	if termDelay > 0 {
		args = append(args, "-term-delay", termDelay.String())
	}
	cmd := exec.Command(self, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		fail(err)
	}
}

func serve(addr string) {
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fail(err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "fakesvc:", err)
	os.Exit(1)
}
