package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSession(t *testing.T) {
	env := map[string]string{"LUMIQOT_SESSION_ID": "common", "LUMIQOT_SESSION_PROVIDER": "custom", "LUMIQOT_SESSION_HOST": "source", "CLAUDE_CODE_SESSION_ID": "c", "CODEX_THREAD_ID": "t", "CODEX_SESSION_ID": "s"}
	for _, tc := range []struct{ key, id, provider string }{
		{"LUMIQOT_SESSION_ID", "common", "custom"}, {"CLAUDE_CODE_SESSION_ID", "c", "claude"}, {"CODEX_THREAD_ID", "t", "codex"}, {"CODEX_SESSION_ID", "s", "codex"}, {"", "", ""},
	} {
		e := session(func(k string) string { return env[k] })
		if e.SessionID != tc.id || e.Provider != tc.provider || e.SessionHost != "source" {
			t.Fatal(e)
		}
		delete(env, tc.key)
		delete(env, "LUMIQOT_SESSION_PROVIDER")
	}
}

const issue = "http://git.example:3000/base/a/b/issues/42"

func TestWrapper(t *testing.T) {
	d := t.TempDir()
	build := exec.Command("go", "build", "-o", d+"/gh", ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := os.Symlink("gh", d+"/gt"); err != nil {
		t.Fatal(err)
	}
	fake := d + "/real"
	if err := os.WriteFile(fake, []byte(`#!/bin/sh
printf '%s\n' "$PWD" "$MARK" "$@" >&2
cat >&2
printf '%s\n' "$OUTPUT"
if [ "$RESULT" = signal ]; then kill -TERM $$; fi
exit "$RESULT"
`), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, cli, args, output, result string
		record                          bool
	}{
		{"gh", "gh", "-R a/b issue create -t title -F -", issue, "0", true},
		{"gt", "gt", "--host git.example issue -Ra/b new --title=x", "✓ created\n" + issue, "8", true},
		{"json", "gt", "issue create -tx --json body,url", `{"body":"https://other/a/b/issues/1","url":"` + issue + `"}`, "0", true},
		{"normal", "gh", "issue comment -b create", issue, "19", false},
		{"interactive", "gh", "issue create -t title", issue, "0", false},
		{"dry", "gt", "issue create -tx --dry-run", issue, "0", false},
		{"web", "gh", "issue create -tx -by -w", issue, "0", false},
		{"missing", "gt", "issue create -tx", issue, "0", false},
		{"error", "gh", "issue create -tx -by", "failed " + issue, "1", false},
		{"writeFailure", "gt", "issue create -tx", issue, "0", false},
		{"signal", "gt", "issue create -tx", issue, "signal", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := t.TempDir() + "/events"
			path := log
			if tc.name == "writeFailure" {
				path = d
			}
			args := strings.Fields(tc.args)
			cmd := exec.Command(d+"/"+tc.cli, args...)
			cmd.Dir = d
			cmd.Env = []string{"PATH=/usr/bin", "MARK=a b", "AGENT_TRAIL_REAL_GH=" + fake, "AGENT_TRAIL_REAL_GT=" + fake, "AGENT_TRAIL_EVENTS=" + path, "OUTPUT=" + tc.output, "RESULT=" + tc.result}
			if tc.name != "missing" {
				cmd.Env = append(cmd.Env, "CODEX_THREAD_ID=id")
			}
			cmd.Stdin = strings.NewReader("input")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if cmd.ProcessState == nil {
				t.Fatal(err)
			}
			status := cmd.ProcessState.Sys().(syscall.WaitStatus)
			if tc.result == "signal" {
				if status.Signal() != syscall.SIGTERM {
					t.Fatalf("status %v", status)
				}
			} else if strconv.Itoa(cmd.ProcessState.ExitCode()) != tc.result {
				t.Fatalf("unexpected status %v", status)
			}
			if string(out) != tc.output+"\n" || stderr.String() != d+"\na b\n"+strings.Join(args, "\n")+"\ninput" {
				t.Fatalf("%q %q", out, stderr.String())
			}
			data, err := os.ReadFile(log)
			if !tc.record {
				if !os.IsNotExist(err) {
					t.Fatalf("unexpected event %s", data)
				}
				return
			}
			var e Event
			host, _ := os.Hostname()
			if err != nil || json.Unmarshal(data, &e) != nil || e.IssueURL != issue || e.CLI != tc.cli || e.SessionID != "id" || e.CWD != d || e.Host != host || e.Time.IsZero() || e.Action != "issue.create" {
				t.Fatalf("%s %v", data, err)
			}
		})
	}
	cmd := exec.Command(d + "/gh")
	cmd.Env = []string{"AGENT_TRAIL_REAL_GH=" + d + "/gt"}
	if out, _ := cmd.CombinedOutput(); !bytes.Contains(out, []byte("points to this wrapper")) {
		t.Fatalf("%s", out)
	}
}

func TestLiveForwarding(t *testing.T) {
	d := t.TempDir()
	if out, err := exec.Command("go", "build", "-o", d+"/gt", ".").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	fake := d + "/real"
	if err := os.WriteFile(fake, []byte(`#!/bin/sh
trap 'exit 23' TERM
echo ready
read -r line
`), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, d+"/gt", "issue", "create", "--title=x")
	cmd.Env = []string{"AGENT_TRAIL_REAL_GT=" + fake, "AGENT_TRAIL_EVENTS=" + d + "/events", "CODEX_SESSION_ID=id"}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(out).ReadString('\n'); line != "ready\n" || err != nil {
		t.Fatal(line, err)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); cmd.ProcessState.ExitCode() != 23 {
		t.Fatalf("expected child's trap to run: %v", err)
	}
}
