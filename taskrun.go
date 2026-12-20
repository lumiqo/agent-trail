package main

import (
	"path/filepath"
	"strings"
)

// Flags that take a value, so the value is not mistaken for a subcommand,
// task or recipe. Global and `mise run` flags are mixed: both can appear
// before the task name.
var miseValueFlags = set("-C", "--cd", "-E", "--env", "-j", "--jobs", "-o", "--output", "-s", "--shell",
	"-t", "--tool", "--timeout", "--affected-base", "--affected-head", "--secrets",
	"--allow-env", "--allow-net", "--allow-read", "--allow-write", "--task-cache")

var justValueFlags = set("-f", "--justfile", "-d", "--working-directory", "--shell", "--shell-arg",
	"--dotenv-filename", "--dotenv-path", "--color", "--list-heading", "--list-prefix", "--chooser",
	"--command-color", "--dump-format", "--timestamp-format", "--alias-style", "--tempdir", "--ceiling")

// just flags after which no recipe runs.
var justInfoFlags = set("-l", "--list", "--summary", "-s", "--show", "--dump", "--evaluate", "--choose",
	"-e", "--edit", "--fmt", "--init", "--variables", "--completions", "--changelog", "--groups",
	"-h", "--help", "-V", "--version", "--man", "--request", "--usage")

func set(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, item := range items {
		m[item] = true
	}
	return m
}

// taskInvocation tells whether a mise or just command line runs a task, and
// if so the first task name (empty for a default task or one that cannot be
// told) and the directory the runner starts from, relative to cwd.
type taskInvocation struct {
	task, dir string
}

func flag(arg string) (key, value string, set bool) {
	key, value, set = strings.Cut(arg, "=")
	if len(key) > 2 && key[1] != '-' {
		key, value, set = arg[:2], arg[2:], true
	}
	return
}

// Only `mise run`, `mise r` and `mise tasks run|r` are treated as task runs.
// The `mise TASK` shorthand is not, because any new mise subcommand would
// otherwise be recorded too.
func miseTask(args []string) (taskInvocation, bool) {
	var inv taskInvocation
	var words []string
	running := func() bool {
		return len(words) == 1 && (words[0] == "run" || words[0] == "r") ||
			len(words) == 2 && words[0] == "tasks" && (words[1] == "run" || words[1] == "r")
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			if running() && i+1 < len(args) {
				inv.task = args[i+1]
			}
			return inv, running()
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			key, value, set := flag(arg)
			if miseValueFlags[key] {
				if !set {
					i++
					if i < len(args) {
						value = args[i]
					}
				}
				if key == "-C" || key == "--cd" {
					inv.dir = value
				}
			}
			continue
		}
		if running() {
			inv.task = arg
			return inv, true
		}
		words = append(words, arg)
		if len(words) > 2 {
			return inv, false
		}
	}
	return inv, running()
}

func justTask(args []string) (taskInvocation, bool) {
	var inv taskInvocation
	var justfile string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			if i+1 < len(args) {
				inv.task = args[i+1]
			}
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			key, value, set := flag(arg)
			if justInfoFlags[key] {
				return inv, false
			}
			if key == "-c" || key == "--command" {
				break // The rest is the command to run.
			}
			if key == "--set" {
				i += 2
				continue
			}
			if justValueFlags[key] {
				if !set {
					i++
					if i < len(args) {
						value = args[i]
					}
				}
				switch key {
				case "-d", "--working-directory":
					inv.dir = value
				case "-f", "--justfile":
					justfile = value
				}
			}
			continue
		}
		if strings.Contains(arg, "=") {
			continue // A variable override such as name=value.
		}
		inv.task = arg
		break
	}
	if inv.dir == "" && justfile != "" {
		inv.dir = filepath.Dir(justfile)
	}
	return inv, true
}
