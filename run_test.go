package main

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestTaskInvocation(t *testing.T) {
	for _, tc := range []struct {
		cli, args string
		ok        bool
		want      taskInvocation
	}{
		{"mise", "run build", true, taskInvocation{task: "build"}},
		{"mise", "r -j 2 test:unit --flag", true, taskInvocation{task: "test:unit"}},
		{"mise", "-C sub --env ci run --output prefix deploy", true, taskInvocation{task: "deploy", dir: "sub"}},
		{"mise", "--cd=sub tasks run lint", true, taskInvocation{task: "lint", dir: "sub"}},
		{"mise", "run", true, taskInvocation{}},
		{"mise", "run -- build", true, taskInvocation{task: "build"}},
		{"mise", "ls", false, taskInvocation{}},
		{"mise", "exec node -- run", false, taskInvocation{}},
		{"mise", "tasks ls", false, taskInvocation{}},
		{"mise", "build", false, taskInvocation{}},
		{"just", "", true, taskInvocation{}},
		{"just", "build arg", true, taskInvocation{task: "build"}},
		{"just", "--justfile /p/justfile -- test", true, taskInvocation{task: "test", dir: "/p"}},
		{"just", "-d work --set a b mode=x check", true, taskInvocation{task: "check", dir: "work"}},
		{"just", "--list", false, taskInvocation{}},
		{"just", "-f x --show build", false, taskInvocation{}},
	} {
		check := miseTask
		if tc.cli == "just" {
			check = justTask
		}
		got, ok := check(strings.Fields(tc.args))
		if ok != tc.ok || ok && got != tc.want {
			t.Errorf("%s %s: %v %+v", tc.cli, tc.args, ok, got)
		}
	}
}

type harness struct {
	t    *testing.T
	dir  string
	bin  string
	runs string
}

func newHarness(t *testing.T) *harness {
	d := t.TempDir()
	h := &harness{t: t, dir: d, bin: filepath.Join(d, "bin", "agent-trail"), runs: filepath.Join(d, "runs")}
	if err := os.MkdirAll(h.runs, 0700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-o", h.bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	return h
}

func (h *harness) env(extra ...string) []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + h.dir, "AGENT_TRAIL_RUNS=" + h.runs,
		"AGENT_TRAIL_EVENTS=" + filepath.Join(h.dir, "events.jsonl")}
	return append(env, extra...)
}

func (h *harness) command(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(h.bin, args...)
	cmd.Args[0] = name
	cmd.Dir = h.dir
	cmd.Env = h.env()
	return cmd
}

func (h *harness) script(name, body string) string {
	path := filepath.Join(h.dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0700); err != nil {
		h.t.Fatal(err)
	}
	return path
}

func (h *harness) only() (string, Run) {
	entries, err := os.ReadDir(h.runs)
	if err != nil || len(entries) != 1 {
		h.t.Fatalf("runs: %v %v", entries, err)
	}
	dir := filepath.Join(h.runs, entries[0].Name())
	var r Run
	data, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err == nil {
		err = json.Unmarshal(data, &r)
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return dir, r
}

// started waits for the only run to record its process ID, which can come after
// the command's first output.
func (h *harness) started() (string, Run) {
	h.t.Helper()
	for i := 0; ; i++ {
		dir, r := h.only()
		if r.PID != 0 {
			return dir, r
		}
		if i == 1000 {
			h.t.Fatalf("no process ID: %+v", r)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (h *harness) log(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "output.log"))
	if err != nil {
		h.t.Fatal(err)
	}
	return string(data)
}

func exitCode(err error) int {
	if e, ok := err.(*exec.ExitError); ok {
		return e.ExitCode()
	}
	if err != nil {
		return -1
	}
	return 0
}

func TestRecordPipe(t *testing.T) {
	h := newHarness(t)
	real := h.script("real-mise", `printf 'out %s\n' "$*"; echo err >&2; echo "id=$AGENT_TRAIL_RUN_ID"; cat; exit 3`+"\n")
	if err := os.Mkdir(filepath.Join(h.dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}

	cmd := h.command("mise", "-C", "sub", "run", "build", "fast")
	cmd.Env = append(cmd.Env, "AGENT_TRAIL_REAL_MISE="+real, "CLAUDE_CODE_SESSION_ID=s1")
	cmd.Stdin = strings.NewReader("input\n")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if code := exitCode(cmd.Run()); code != 3 {
		t.Fatal(code, stderr.String())
	}
	dir, r := h.only()
	if !strings.HasPrefix(stdout.String(), "out -C sub run build fast\nid="+r.RunID+"\ninput\n") || stderr.String() != "err\n" {
		t.Fatalf("%q %q", stdout.String(), stderr.String())
	}
	if r.Version != 1 || r.Source != "mise" || r.Task != "build" || r.Directory != filepath.Join(h.dir, "sub") ||
		r.CWD != h.dir || r.TTY || r.SessionID != "s1" || r.ExitStatus == nil || *r.ExitStatus != 3 || r.EndedAt == nil ||
		!reflect.DeepEqual(r.Argv, []string{"mise", "-C", "sub", "run", "build", "fast"}) || r.PID == 0 {
		t.Fatalf("%+v", r)
	}
	if log := h.log(dir); !strings.Contains(log, "out -C sub run build fast\n") || !strings.Contains(log, "err\n") {
		t.Fatalf("%q", log)
	}
	if locked(dir) {
		t.Fatal("still locked")
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0700 {
		t.Fatal(info.Mode(), err)
	}
	events, _ := os.ReadFile(filepath.Join(h.dir, "events.jsonl"))
	if !strings.Contains(string(events), `"action":"task.run","run_id":"`+r.RunID+`"`) {
		t.Fatalf("%s", events)
	}
}

func TestPassthrough(t *testing.T) {
	h := newHarness(t)
	real := h.script("real", `echo "$*"`+"\n")
	for _, tc := range []struct {
		cli  string
		args []string
		env  string
	}{
		{"mise", []string{"ls"}, ""},
		{"just", []string{"--list"}, ""},
		{"mise", []string{"run", "x"}, "AGENT_TRAIL_RUNS=" + filepath.Join(h.dir, "missing")},
	} {
		cmd := h.command(tc.cli, tc.args...)
		cmd.Env = append(cmd.Env, "AGENT_TRAIL_REAL_"+strings.ToUpper(tc.cli)+"="+real, tc.env)
		out, err := cmd.Output()
		if err != nil || string(out) != strings.Join(tc.args, " ")+"\n" {
			t.Fatalf("%q %v", out, err)
		}
	}
	if entries, _ := os.ReadDir(h.runs); len(entries) != 0 {
		t.Fatal(entries)
	}
}

func TestRecordTTY(t *testing.T) {
	h := newHarness(t)
	cmd := h.command("agent-trail", "run", "--source", "taskdex", "--task", "lumiqot:hello", "--tty", "always", "--",
		"sh", "-c", `if [ -t 0 ] && [ -t 1 ]; then echo tty; fi; printf 'a\nb\n'; read x; echo "got $x"`)
	cmd.Stdin = strings.NewReader("typed\n")
	out, err := cmd.Output()
	if err != nil || string(out) != "tty\na\nb\ngot typed\n" {
		t.Fatalf("%q %v", out, err)
	}
	dir, r := h.only()
	if !r.TTY || r.Source != "taskdex" || r.Task != "lumiqot:hello" || *r.ExitStatus != 0 || r.PGID != r.PID {
		t.Fatalf("%+v", r)
	}
	if log := h.log(dir); log != string(out) {
		t.Fatalf("%q", log)
	}
}

func TestRunning(t *testing.T) {
	h := newHarness(t)
	cmd := h.command("agent-trail", "run", "--", "sh", "-c", "echo started; read x; exit 0")
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "started\n" {
		t.Fatal(line, err)
	}
	dir, r := h.only()
	if !locked(dir) || r.EndedAt != nil || r.Source != "command" {
		t.Fatalf("%+v", r)
	}
	stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, r = h.only(); locked(dir) || r.EndedAt == nil {
		t.Fatalf("%+v", r)
	}
}

func TestKilledRecorder(t *testing.T) {
	h := newHarness(t)
	cmd := h.command("agent-trail", "run", "--", "sh", "-c", "echo started; sleep 5")
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_, _ = bufio.NewReader(stdout).ReadString('\n')
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	dir, r := h.only()
	if locked(dir) || r.EndedAt != nil {
		t.Fatalf("%+v", r)
	}
}

func TestSignal(t *testing.T) {
	h := newHarness(t)
	err := h.command("agent-trail", "run", "--", "sh", "-c", "kill -TERM $$").Run()
	if e, ok := err.(*exec.ExitError); !ok || e.Sys().(syscall.WaitStatus).Signal() != syscall.SIGTERM {
		t.Fatal(err)
	}
	if _, r := h.only(); r.Signal != "SIGTERM" || r.ExitStatus != nil {
		t.Fatalf("%+v", r)
	}
}

func TestNotFound(t *testing.T) {
	h := newHarness(t)
	if code := exitCode(h.command("agent-trail", "run", "--", "/nonexistent").Run()); code != 127 {
		t.Fatal(code)
	}
}

// A process left behind by the command keeps its output after the recorder
// exits, as it would without the recorder.
func TestBackgroundOutput(t *testing.T) {
	h := newHarness(t)
	cmd := h.command("agent-trail", "run", "--", "sh", "-c", "(sleep 1; echo late) & echo early")
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(stdout)
	if line, _ := reader.ReadString('\n'); line != "early\n" {
		t.Fatal(line)
	}
	start := time.Now()
	if err := cmd.Process.Release(); err != nil {
		t.Fatal(err)
	}
	dir := ""
	for time.Since(start) < 900*time.Millisecond {
		var r Run
		dir, r = h.only()
		if r.EndedAt != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, r := h.only(); r.EndedAt == nil {
		t.Fatal("recorder waited for the background process")
	}
	if line, _ := reader.ReadString('\n'); line != "late\n" {
		t.Fatal(line)
	}
	time.Sleep(100 * time.Millisecond)
	if log := h.log(dir); log != "early\nlate\n" {
		t.Fatalf("%q", log)
	}
}

func TestPrune(t *testing.T) {
	h := newHarness(t)
	old := filepath.Join(h.runs, "20200101T000000Z-00000000")
	keep := filepath.Join(h.runs, time.Now().UTC().Format(idLayout)+"-11111111")
	for _, dir := range []string{old, keep} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.command("agent-trail", "run", "--", "true").Run(); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(h.runs)
	if _, err := os.Stat(old); err == nil || len(entries) != 2 {
		t.Fatal(entries)
	}
}

func TestLauncherFindsRealCLI(t *testing.T) {
	h := newHarness(t)
	bin := filepath.Dir(h.bin)
	launcher, err := os.ReadFile("launcher/agent-trail-cli")
	if err != nil {
		t.Fatal(err)
	}
	// As installed: agent-trail sits next to the file the launcher resolves to.
	if err := os.WriteFile(filepath.Join(bin, "agent-trail-cli"), launcher, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("agent-trail-cli", filepath.Join(bin, "just")); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(h.dir, "other")
	if err := os.Mkdir(other, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "just"), []byte("#!/bin/sh\necho \"real $*\"\n"), 0700); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(filepath.Join(bin, "just"), "build")
	cmd.Env = h.env()
	cmd.Env[0] = "PATH=" + bin + ":" + other + ":/usr/bin:/bin"
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "real build\n" {
		t.Fatalf("%q %v", out, err)
	}
	if _, r := h.only(); r.Source != "just" || r.Task != "build" {
		t.Fatalf("%+v", r)
	}

	cmd = exec.Command(filepath.Join(bin, "just"), "build")
	cmd.Env = h.env()
	cmd.Env[0] = "PATH=" + bin + ":/usr/bin:/bin"
	out, err = cmd.CombinedOutput()
	if exitCode(err) != 127 || string(out) != "just: command not found\n" {
		t.Fatalf("%q %v", out, err)
	}
}

func alive(pid int) bool {
	// A zombie still answers kill(0); count it as gone.
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return false
	}
	fields := strings.Fields(string(data[strings.LastIndexByte(string(data), ')')+1:]))
	return len(fields) > 0 && fields[0] != "Z"
}

func TestStopGroup(t *testing.T) {
	h := newHarness(t)
	cmd := h.command("agent-trail", "run", "--", "sh", "-c", `sleep 30 & echo "$!"; wait`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // No controlling terminal.
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	sleeper, _ := strconv.Atoi(strings.TrimSpace(line))
	dir, r := h.started()
	if r.RecorderPID != cmd.Process.Pid || r.PGID != r.PID || !locked(dir) {
		t.Fatalf("%+v", r)
	}
	if err := syscall.Kill(r.RecorderPID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	if e, ok := err.(*exec.ExitError); !ok || e.Sys().(syscall.WaitStatus).Signal() != syscall.SIGTERM {
		t.Fatal(err)
	}
	if _, r = h.only(); r.Signal != "SIGTERM" {
		t.Fatalf("%+v", r)
	}
	for i := 0; alive(sleeper); i++ {
		if i == 50 {
			t.Fatal("the background process outlived the run")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestIgnoredSignalStaysIgnored(t *testing.T) {
	h := newHarness(t)
	run := h.command("agent-trail", "run", "--", "sh", "-c", "kill -HUP $$; echo survived")
	cmd := exec.Command("/bin/sh", append([]string{"-c", `trap "" HUP; exec "$0" "$@"`, run.Path}, run.Args[1:]...)...)
	cmd.Env, cmd.Dir = run.Env, run.Dir
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "survived\n" {
		t.Fatalf("%q %v", out, err)
	}
}

func TestKilledRecorderTakesCommand(t *testing.T) {
	h := newHarness(t)
	cmd := h.command("agent-trail", "run", "--", "sh", "-c", "echo started; exec sleep 30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_, _ = bufio.NewReader(stdout).ReadString('\n')
	_, r := h.started()
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	for i := 0; alive(r.PID); i++ {
		if i == 50 {
			t.Fatal("the command outlived its recorder")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
