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

const usage = `usage: gh|gt|mise|just [ARGS...]  (invoked through the launcher, see launcher/agent-trail-cli)
       agent-trail run [--source NAME] [--task NAME] [--tty auto|always|never] -- COMMAND [ARGS...]
       agent-trail git-hook NAME [ARGS...]  (invoked by hooks/agent-trail-hook)`

func main() {
	cli := filepath.Base(os.Args[0])
	switch cli {
	case "gh", "gt":
		issueCreate(cli, realCLI(cli))
	case "mise", "just":
		path := realCLI(cli)
		check := miseTask
		if cli == "just" {
			check = justTask
		}
		inv, ok := check(os.Args[1:])
		runs := runsPath(os.Getenv)
		if !ok || runs == "" {
			fail(syscall.Exec(path, os.Args, os.Environ()))
		}
		os.Exit(record(runs, runOpts{path: path, argv: os.Args, source: cli, task: inv.task, dir: inv.dir, tty: os.Getenv("AGENT_TRAIL_TTY")}))
	}
	if len(os.Args) > 2 && os.Args[1] == "git-hook" {
		gitHook(os.Args[2], os.Args[3:], os.Stdin)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "run" {
		os.Exit(runCommand(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "drain" {
		drain(os.Args[2:])
		return
	}
	fmt.Fprintln(os.Stderr, usage)
	os.Exit(2)
}

// runCommand is `agent-trail run`, used by taskdex to record commands that
// are not mise or just tasks.
func runCommand(args []string) int {
	o := runOpts{source: "command", tty: os.Getenv("AGENT_TRAIL_TTY")}
	for len(args) > 0 && args[0] != "--" {
		key, value, set := strings.Cut(args[0], "=")
		if !set {
			if len(args) < 2 {
				break
			}
			value, args = args[1], args[1:]
		}
		args = args[1:]
		switch key {
		case "--source":
			o.source = value
		case "--task":
			o.task = value
		case "--tty":
			if value != "auto" && value != "always" && value != "never" {
				fmt.Fprintln(os.Stderr, "agent-trail: --tty must be auto, always or never")
				return 2
			}
			o.tty = value
		default:
			fmt.Fprintln(os.Stderr, usage)
			return 2
		}
	}
	if len(args) < 2 || args[0] != "--" {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	o.argv = args[1:]
	path, err := exec.LookPath(o.argv[0])
	if err == nil {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "agent-trail: %v\n", err)
		return 127
	}
	o.path = path
	runs := runsPath(os.Getenv)
	if runs == "" {
		return passthrough(o)
	}
	return record(runs, o)
}

// realCLI is the program the launcher found for cli, as an absolute path.
func realCLI(cli string) string {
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
	return path
}

func issueCreate(cli, path string) {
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
	signal.Notify(signals, forwarded...)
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
				return reraise(status.Signal())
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
