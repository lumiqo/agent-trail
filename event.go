package main

import (
	"encoding/json"
	"os"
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
func eventsPath(get func(string) string) JSONL {
	if p := get("AGENT_TRAIL_EVENTS"); p != "" {
		return JSONL(p)
	}
	return JSONL(get("SESSIONDEX_EVENTS"))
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
