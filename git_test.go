package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemote(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:token@github.com/a/b.git": "https://github.com/a/b.git",
		"git@github.com:a/b.git":                "git@github.com:a/b.git",
		"/srv/mirror/b":                         "/srv/mirror/b",
		"":                                      "",
	} {
		if got := remote(in); got != want {
			t.Errorf("remote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGitHook(t *testing.T) {
	// Older Git ignores hooks defined in its configuration.
	var major, minor int
	version, _ := exec.Command("git", "version").Output()
	if fmt.Sscanf(string(version), "git version %d.%d", &major, &minor); major < 2 || major == 2 && minor < 54 {
		t.Skipf("Git 2.54 or newer required, found %s", version)
	}
	// The positive hook tests need a repository outside /tmp.
	t.Setenv("TMPDIR", "/var/tmp")
	d := t.TempDir()
	bin := filepath.Join(d, "agent-trail")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	repo, events := filepath.Join(d, "repo"), filepath.Join(d, "events.jsonl")
	config := filepath.Join(d, "gitconfig")
	if err := os.WriteFile(config, []byte(`[hook "agent-trail-commit"]
	event = post-commit
	command = `+bin+` git-hook post-commit
[hook "agent-trail-rewrite"]
	event = post-rewrite
	command = `+bin+` git-hook post-rewrite
`), 0644); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(),
		"GIT_CONFIG_GLOBAL="+config, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.invalid",
		"GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.invalid",
		"AGENT_TRAIL_BIN="+bin, "AGENT_TRAIL_EVENTS="+events, "SESSIONDEX_EVENTS=",
		"LUMIQOT_SESSION_ID=", "CODEX_THREAD_ID=", "CODEX_SESSION_ID=", "CLAUDE_CODE_SESSION_ID=")
	run := func(extra []string, args ...string) error {
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = repo, append(append([]string{}, env...), extra...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Logf("git %v: %v %s", args, err, out)
		}
		return err
	}
	must := func(extra []string, args ...string) {
		t.Helper()
		if err := run(extra, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(repo, 0755); err != nil {
		t.Fatal(err)
	}
	must(nil, "init", "-q", "-b", "main")
	must(nil, "remote", "add", "origin", "https://user:secret@example.invalid/a/b.git")
	claude := []string{"CLAUDE_CODE_SESSION_ID=s1"}
	tmp, err := os.MkdirTemp("/tmp", "hook-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmp)
	must(nil, "-C", tmp, "init", "-q")
	must(claude, "-C", tmp, "commit", "--allow-empty", "-qm", "ignored")
	must(claude, "-C", tmp, "commit", "--allow-empty", "--amend", "-qm", "ignored again")
	if _, err := os.Stat(events); !os.IsNotExist(err) {
		t.Fatalf("unexpected events for /tmp: %v", err)
	}

	// The repository's own hooks keep working and can still block a commit.
	local := filepath.Join(repo, ".git", "hooks")
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(local, name), []byte("#!/bin/sh\n"+body), 0755); err != nil {
			t.Fatal(err)
		}
	}
	write("pre-commit", "test ! -e block\n")
	write("post-rewrite", "cat > \"$(git rev-parse --git-dir)/rewritten-$1\"\n")
	if err := os.WriteFile(filepath.Join(repo, "block"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	must(nil, "add", "block")
	if run(claude, "commit", "-q", "-m", "blocked") == nil {
		t.Fatal("local pre-commit hook did not block the commit")
	}
	must(nil, "rm", "-q", "--cached", "block")
	os.Remove(filepath.Join(repo, "block"))

	os.WriteFile(filepath.Join(repo, "f"), []byte("1\n"), 0644)
	must(nil, "add", "f")
	must(nil, "commit", "-q", "-m", "by a person") // no session: not recorded
	os.WriteFile(filepath.Join(repo, "f"), []byte("2\n"), 0644)
	must(claude, "commit", "-q", "-am", "by claude")
	must(append(claude, "AGENT_TRAIL_DISABLE=1"), "commit", "-q", "--allow-empty", "-m", "disabled")
	must(nil, "commit", "-q", "--amend", "--allow-empty", "-m", "amended by a person")

	var got []Event
	f, err := os.Open(events)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		var e Event
		if err := json.Unmarshal(s.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		got = append(got, e)
	}
	if len(got) != 2 {
		t.Fatalf("got %d events: %+v", len(got), got)
	}
	c, r := got[0], got[1]
	top, _ := filepath.EvalSymlinks(repo)
	if c.Action != "git.commit" || c.SessionID != "s1" || c.Provider != "claude" || c.CLI != "git" ||
		c.Ref != "refs/heads/main" || len(c.Commit) != 40 || len(c.PatchID) != 40 || c.Repo != top ||
		c.Remote != "https://example.invalid/a/b.git" || c.Time.IsZero() {
		t.Fatalf("commit event %+v", c)
	}
	if r.Action != "git.rewrite" || r.Rewrite != "amend" || r.SessionID != "" || r.OldCommit == "" || r.Commit == r.OldCommit {
		t.Fatalf("rewrite event %+v", r)
	}
	// The repository's post-rewrite hook received the same input.
	data, err := os.ReadFile(filepath.Join(repo, ".git", "rewritten-amend"))
	if err != nil || !strings.HasPrefix(string(data), r.OldCommit+" "+r.Commit) {
		t.Fatalf("local post-rewrite got %q %v", data, err)
	}
}

func TestEventsPath(t *testing.T) {
	home := t.TempDir()
	env := map[string]string{"HOME": home}
	get := func(k string) string { return env[k] }
	if p := eventsPath(get); p != "" {
		t.Fatalf("recording without the state directory: %q", p)
	}
	dir := filepath.Join(home, ".local", "state", "agent-trail")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if p := eventsPath(get); string(p) != filepath.Join(dir, "events.jsonl") {
		t.Fatalf("default %q", p)
	}
	env["XDG_STATE_HOME"] = filepath.Join(home, "state")
	if p := eventsPath(get); p != "" {
		t.Fatalf("XDG_STATE_HOME ignored: %q", p)
	}
	env["SESSIONDEX_EVENTS"] = "/old"
	if p := eventsPath(get); p != "/old" {
		t.Fatalf("SESSIONDEX_EVENTS ignored: %q", p)
	}
	env["AGENT_TRAIL_EVENTS"] = "/new"
	if p := eventsPath(get); p != "/new" {
		t.Fatalf("AGENT_TRAIL_EVENTS ignored: %q", p)
	}
}
