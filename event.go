package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

type Event struct {
	SessionID   string    `json:"session_id"`
	Provider    string    `json:"session_provider"`
	SessionHost string    `json:"session_host"`
	Host        string    `json:"host"`
	CWD         string    `json:"cwd"`
	Time        time.Time `json:"time"`
	CLI         string    `json:"cli"`
	Action      string    `json:"action"`
	IssueURL    string    `json:"issue_url,omitempty"`

	// git.commit and git.rewrite
	Repo      string `json:"repo,omitempty"`
	Remote    string `json:"remote,omitempty"`
	Ref       string `json:"ref,omitempty"`
	Commit    string `json:"commit,omitempty"`
	PatchID   string `json:"patch_id,omitempty"`
	OldCommit string `json:"old_commit,omitempty"`
	Rewrite   string `json:"rewrite,omitempty"`
}

// eventsPath prefers AGENT_TRAIL_EVENTS and accepts the older SESSIONDEX_EVENTS.
// Otherwise it uses $XDG_STATE_HOME/agent-trail/events.jsonl (default
// ~/.local/state/agent-trail/events.jsonl), but only when that directory
// already exists: creating the directory is what turns recording on.
func eventsPath(get func(string) string) JSONL {
	for _, key := range []string{"AGENT_TRAIL_EVENTS", "SESSIONDEX_EVENTS"} {
		if p := get(key); p != "" {
			return JSONL(p)
		}
	}
	state := get("XDG_STATE_HOME")
	if !filepath.IsAbs(state) {
		if home := get("HOME"); filepath.IsAbs(home) {
			state = filepath.Join(home, ".local", "state")
		} else {
			return ""
		}
	}
	dir := filepath.Join(state, "agent-trail")
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return ""
	}
	return JSONL(filepath.Join(dir, "events.jsonl"))
}

func session(get func(string) string) Event {
	e := Event{SessionID: get("LUMIQOT_SESSION_ID"), Provider: get("LUMIQOT_SESSION_PROVIDER"), SessionHost: get("LUMIQOT_SESSION_HOST")}
	if e.SessionID == "" {
		for _, v := range []struct{ key, provider string }{{"CLAUDE_CODE_SESSION_ID", "claude"}, {"CODEX_THREAD_ID", "codex"}, {"CODEX_SESSION_ID", "codex"}} {
			if id := get(v.key); id != "" {
				e.SessionID = id
				if e.Provider == "" {
					e.Provider = v.provider
				}
				break
			}
		}
	}
	return e
}

type Sink interface{ Record(Event) error }
type JSONL string

func (path JSONL) Record(e Event) error {
	f, err := os.OpenFile(string(path), os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return os.ErrInvalid
	}
	return json.NewEncoder(f).Encode(e)
}
