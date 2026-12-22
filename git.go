package main

import (
	"bufio"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

// gitHook records which agent session made a commit. Git runs it as a hook
// defined in its configuration (hook.NAME.event and hook.NAME.command, Git
// 2.54 or newer), next to the repository's own hooks. It only reads the
// repository and appends to the events file: it never changes the commit,
// prints nothing and always exits 0, so Git behaves exactly as without it.
func gitHook(name string, args []string, stdin io.Reader) {
	sink := eventsPath(os.Getenv)
	if sink == "" || os.Getenv("AGENT_TRAIL_DISABLE") == "1" {
		return
	}
	e := session(os.Getenv)
	e.CLI = "git"
	e.Host, _ = os.Hostname()
	e.CWD, _ = os.Getwd()
	e.Repo = git("rev-parse", "--show-toplevel")
	if e.Repo == "/tmp" || strings.HasPrefix(e.Repo, "/tmp/") {
		return
	}
	e.Remote = remote(git("remote", "get-url", "--push", "origin"))
	switch name {
	case "post-commit":
		// Commits made by people have no session to link to.
		if e.SessionID == "" {
			return
		}
		e.Action = "git.commit"
		e.Commit = git("rev-parse", "--verify", "-q", "HEAD")
		if e.Commit == "" {
			return
		}
		e.Ref = git("symbolic-ref", "-q", "HEAD")
		e.PatchID = patchID(e.Commit)
		e.Time = time.Now().UTC()
		_ = sink.Record(e)
	case "post-rewrite":
		// Amend and rebase replace commits. Record every mapping, even without
		// a session, so earlier git.commit records can be followed to the
		// commits that are eventually pushed.
		if len(args) > 0 {
			e.Rewrite = args[0]
		}
		e.Action = "git.rewrite"
		e.Ref = git("symbolic-ref", "-q", "HEAD")
		s := bufio.NewScanner(stdin)
		for s.Scan() {
			f := strings.Fields(s.Text())
			if len(f) < 2 {
				continue
			}
			e.OldCommit, e.Commit = f[0], f[1]
			e.Time = time.Now().UTC()
			_ = sink.Record(e)
		}
	}
}

func git(args ...string) string {
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// patchID identifies the change itself, so a commit can still be matched
// after a rebase, cherry-pick or squash changes its hash. Merges have none.
func patchID(commit string) string {
	diff := exec.Command("git", "diff-tree", "-p", "--root", commit)
	id := exec.Command("git", "patch-id", "--stable")
	pipe, err := diff.StdoutPipe()
	if err != nil {
		return ""
	}
	id.Stdin = pipe
	if diff.Start() != nil {
		return ""
	}
	out, _ := id.Output()
	_ = diff.Wait()
	if f := strings.Fields(string(out)); len(f) > 0 {
		return f[0]
	}
	return ""
}

// remote drops credentials that may be embedded in an HTTP(S) remote URL.
func remote(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		if strings.Contains(s, "://") {
			return ""
		}
		return s // scp-like user@host:path or a local path
	}
	u.User = nil
	return u.String()
}
