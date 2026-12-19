package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const usage = `usage: gh|gt [ARGS...]           (invoked through the launcher, see launcher/agent-trail-cli)
       agent-trail git-hook NAME [ARGS...]  (invoked by hooks/agent-trail-hook)`

func main() {
	cli := filepath.Base(os.Args[0])
	if cli != "gh" && cli != "gt" {
		if len(os.Args) > 2 && os.Args[1] == "git-hook" {
			gitHook(os.Args[2], os.Args[3:], os.Stdin)
			return
		}
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	key := "AGENT_TRAIL_REAL_" + strings.ToUpper(cli)
	path := os.Getenv(key)
	if !filepath.IsAbs(path) {
		fail(key + " must be an absolute path")
	}
	self, err := os.Stat("/proc/self/exe")
	if err != nil {
		fail(err)
	}
	target, err := os.Stat(path)
	if err != nil {
		fail(err)
	}
	if os.SameFile(self, target) {
		fail(key + " points to this wrapper")
	}

	e := session(os.Getenv)
	sink := eventsPath(os.Getenv)
	mode := creation(cli, os.Args[1:])
	if e.SessionID == "" || sink == "" || mode == skip {
		fail(syscall.Exec(path, os.Args, os.Environ()))
	}
	e.CLI, e.Action = cli, "issue.create"
	e.Host, _ = os.Hostname()
	e.CWD, _ = os.Getwd()
	cmd := exec.Command(path, os.Args[1:]...)
	cmd.Args[0] = os.Args[0]
	os.Exit(observe(cmd, e, mode, sink))
}

func fail(err any) {
	fmt.Fprintln(os.Stderr, "agent-trail:", err)
	os.Exit(126)
}

// Bound memory independently of the amount of stdout forwarded.
type capture struct{ bytes.Buffer }

const limit = 4 << 20

func (c *capture) Write(p []byte) (int, error) {
	c.Buffer.Write(p[:min(len(p), limit+1-c.Len())])
	return len(p), nil
}

func observe(cmd *exec.Cmd, e Event, mode format, sink Sink) int {
	var output capture
	cmd.Stdin, cmd.Stderr = os.Stdin, os.Stderr
	cmd.Stdout = io.MultiWriter(os.Stdout, &output)
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGUSR1, syscall.SIGUSR2)
	if err := cmd.Start(); err != nil {
		fail(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case sig := <-signals:
			_ = cmd.Process.Signal(sig)
		case err := <-done:
			signal.Stop(signals)
			status := cmd.ProcessState.Sys().(syscall.WaitStatus)
			if status.Signaled() {
				sig := status.Signal()
				signal.Reset(sig)
				if syscall.Kill(os.Getpid(), sig) == nil {
					// Allow the runtime to deliver the signal before the fallback exit.
					time.Sleep(time.Second)
				}
				return 128 + int(sig)
			}
			// Both CLIs can report a created issue before a follow-up operation fails.
			if output.Len() <= limit {
				if url := mode.extract(output.Bytes()); url != "" {
					e.Time, e.IssueURL = time.Now().UTC(), url
					_ = sink.Record(e)
				}
			}
			if err != nil && status.ExitStatus() == 0 {
				return 1
			}
			return status.ExitStatus()
		}
	}
}
