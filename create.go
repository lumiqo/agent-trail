package main

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

type format int

const (
	skip format = iota
	plain
	object
)

// Consume flag values even when they look like commands or other flags.
func creation(cli string, args []string) format {
	var words []string
	var title, body, noInput, jq bool
	mode := plain
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			words = append(words, arg)
			continue
		}
		key, value, set := strings.Cut(arg, "=")
		if len(key) > 2 && key[1] != '-' {
			key, value, set = arg[:2], arg[2:], true
		}
		switch key {
		case "--no-input":
			noInput = !set || value == "true"
			continue
		case "--debug", "--yes", "-y":
			continue
		case "-t", "--title", "-b", "--body", "-F", "--body-file", "--json", "--jq", "-q",
			"-R", "--repo", "--remote", "--cwd", "--host", "--user", "--sudo",
			"-a", "--assignee", "--attach", "--attachment", "--blocked-by", "--blocking", "--deadline",
			"-l", "--label", "-m", "--milestone", "--parent", "-p", "--project", "--ref", "-T", "--template", "--type":
			if !set {
				i++
				if i >= len(args) {
					return skip
				}
				value = args[i]
			}
			switch key {
			case "-t", "--title":
				title = strings.TrimSpace(value) != ""
			case "-b", "--body", "-F", "--body-file":
				body = true
			case "--json":
				mode = object
			case "--jq", "-q":
				if strings.TrimSpace(value) != ".url" {
					return skip
				}
				jq = true
			}
		default:
			return skip // Includes web, editor, help, dry-run and interactive.
		}
	}
	if len(words) != 2 || words[0] != "issue" || (words[1] != "create" && words[1] != "new") {
		return skip
	}
	if cli == "gh" && (!title || !body) || cli == "gt" && !title && !noInput {
		return skip
	}
	if jq {
		return plain
	}
	return mode
}

var issueURL = regexp.MustCompile(`^https?://[A-Za-z0-9._:\[\]-]+/([^/?#\s]+/)*[^/?#\s]+/[^/?#\s]+/issues/[1-9][0-9]*/?$`)

func (mode format) extract(data []byte) string {
	if mode == object {
		var item struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(data, &item) == nil && issueURL.MatchString(item.URL) {
			return item.URL
		}
		return ""
	}
	var found string
	for _, line := range bytes.Split(data, []byte("\n")) {
		s := string(bytes.TrimSpace(line))
		if issueURL.MatchString(s) {
			if found != "" && found != s {
				return ""
			}
			found = s
		}
	}
	return found
}
