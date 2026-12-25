package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	runVersion = 1
	idLayout   = "20060102T150405Z"
	// Output after this many bytes is dropped and the run is marked truncated.
	logLimit = 64 << 20
	keepDays = 14
	// How long output is still read after the command exits before the
	// remaining readers are handed to a detached drainer.
	drainGrace = 200 * time.Millisecond
)

// Run is run.json, read by taskdex. Fields are only added, never changed in
// meaning, without raising runVersion.
type Run struct {
	Version     int        `json:"version"`
	RunID       string     `json:"run_id"`
	Source      string     `json:"source"`
	Task        string     `json:"task"`
	Argv        []string   `json:"argv"`
	CWD         string     `json:"cwd"`
	Directory   string     `json:"directory"`
	Host        string     `json:"host"`
	SessionID   string     `json:"session_id"`
	Provider    string     `json:"session_provider"`
	SessionHost string     `json:"session_host"`
	ParentRunID string     `json:"parent_run_id,omitempty"`
	PID         int        `json:"pid,omitempty"`
	PGID        int        `json:"pgid,omitempty"`
	RecorderPID int        `json:"recorder_pid,omitempty"`
	TTY         bool       `json:"tty"`
	StartedAt   time.Time  `json:"started_at"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
	ExitStatus  *int       `json:"exit_status,omitempty"`
	Signal      string     `json:"signal,omitempty"`
	Error       string     `json:"error,omitempty"`
	Truncated   bool       `json:"truncated,omitempty"`
}

type runOpts struct {
	path         string   // absolute path of the program
	argv         []string // argv[0] is the name it is run as
	source, task string
	dir          string // directory the runner starts from, relative to cwd
	tty          string // auto, always or never
}

func stateHome(get func(string) string) string {
	state := get("XDG_STATE_HOME")
	if filepath.IsAbs(state) {
		return state
	}
	if home := get("HOME"); filepath.IsAbs(home) {
		return filepath.Join(home, ".local", "state")
	}
	return ""
}

func isDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

// runsPath is AGENT_TRAIL_RUNS, or $XDG_STATE_HOME/agent-trail/runs. Either
// must already be a directory: creating it is what turns recording on.
func runsPath(get func(string) string) string {
	path := get("AGENT_TRAIL_RUNS")
	if path == "" {
		state := stateHome(get)
		if state == "" {
			return ""
		}
		path = filepath.Join(state, "agent-trail", "runs")
	}
	if !filepath.IsAbs(path) || !isDir(path) {
		return ""
	}
	return path
}

func useTTY(mode string) bool {
	switch mode {
	case "always":
		return true
	case "never":
		return false
	}
	return isTerminal(0) && isTerminal(1) && foreground(0)
}

func passthrough(o runOpts) int {
	fail(syscall.Exec(o.path, o.argv, os.Environ()))
	return 126
}

// record runs the command like exec would, while keeping its state and
// output under runs/<id>/. The lock file stays locked for as long as this
// process lives, which is how readers tell a running command from one whose
// recorder was killed.
func record(runs string, o runOpts) int {
	start := time.Now().UTC()
	random := make([]byte, 4)
	_, _ = rand.Read(random)
	id := start.Format(idLayout) + "-" + hex.EncodeToString(random)
	dir := filepath.Join(runs, id)
	if os.Mkdir(dir, 0700) != nil {
		return passthrough(o)
	}
	lock, err := create(filepath.Join(dir, "lock"), os.O_RDWR)
	if err == nil {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
	}
	var logFile *os.File
	if err == nil {
		logFile, err = create(filepath.Join(dir, "output.log"), os.O_WRONLY|os.O_APPEND)
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return passthrough(o)
	}
	defer runtime.KeepAlive(lock) // Closing the file would release the lock.
	prune(runs, start)

	e := session(os.Getenv)
	r := Run{Version: runVersion, RunID: id, Source: o.source, Task: o.task, Argv: o.argv,
		SessionID: e.SessionID, Provider: e.Provider, SessionHost: e.SessionHost,
		ParentRunID: os.Getenv("AGENT_TRAIL_RUN_ID"), TTY: useTTY(o.tty), StartedAt: start,
		RecorderPID: os.Getpid()}
	r.Host, _ = os.Hostname()
	r.CWD, _ = os.Getwd()
	r.Directory = r.CWD
	if o.dir != "" {
		r.Directory = o.dir
		if !filepath.IsAbs(o.dir) {
			r.Directory = filepath.Join(r.CWD, o.dir)
		}
	}

	log := &capped{f: logFile, max: logLimit}
	cmd := exec.Command(o.path, o.argv[1:]...)
	cmd.Args[0] = o.argv[0]
	cmd.Env = append(os.Environ(), "AGENT_TRAIL_RUN_ID="+id)
	// The command leads its own process group whenever that cannot take the
	// terminal away from it, so that stopping the run also stops the
	// processes it started.
	group := r.TTY || !controllingTerminal()
	var rio runIO = &pipeIO{log: log, group: group}
	if r.TTY {
		rio = &ptyIO{log: log}
	}
	// Written before the command starts, so a reader that sees its output
	// also finds the run; rewritten with the process ID once it is known.
	_ = writeRun(dir, r)
	// Caught from before the command starts, so that a signal sent as soon as
	// the run is visible still reaches the command and the run gets its end.
	// Ignored signals (nohup) wait until it has started: catching them earlier
	// would keep the command from inheriting that they are ignored.
	signals := make(chan os.Signal, 8)
	for _, sig := range forwarded {
		if !signal.Ignored(sig) {
			signal.Notify(signals, sig)
		}
	}
	defer signal.Stop(signals)
	if err := rio.start(cmd); err != nil {
		code := 126
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			code = 127
		}
		fmt.Fprintf(os.Stderr, "%s: %v\n", o.argv[0], err)
		now := time.Now().UTC()
		r.EndedAt, r.ExitStatus, r.Error = &now, &code, err.Error()
		_ = writeRun(dir, r)
		return code
	}
	signal.Notify(signals, forwarded...)
	r.PID = cmd.Process.Pid
	if group {
		r.PGID = r.PID
	}
	_ = writeRun(dir, r)
	if sink := eventsPath(os.Getenv); sink != "" && e.SessionID != "" {
		e.Host, e.CWD, e.Time = r.Host, r.CWD, start
		e.CLI, e.Action, e.RunID = o.source, "task.run", id
		_ = sink.Record(e)
	}

	status, err := wait(cmd, group, signals)
	rio.finish()
	now := time.Now().UTC()
	r.EndedAt, r.Truncated = &now, log.truncated()
	code := status.ExitStatus()
	if status.Signaled() {
		r.Signal = signalName(status.Signal())
	} else {
		if err != nil && code == 0 {
			code = 1
		}
		r.ExitStatus = &code
	}
	_ = writeRun(dir, r)
	if status.Signaled() {
		return reraise(status.Signal())
	}
	return code
}

var signalNames = map[syscall.Signal]string{syscall.SIGHUP: "SIGHUP", syscall.SIGINT: "SIGINT",
	syscall.SIGQUIT: "SIGQUIT", syscall.SIGABRT: "SIGABRT", syscall.SIGKILL: "SIGKILL", syscall.SIGSEGV: "SIGSEGV",
	syscall.SIGPIPE: "SIGPIPE", syscall.SIGALRM: "SIGALRM", syscall.SIGTERM: "SIGTERM",
	syscall.SIGUSR1: "SIGUSR1", syscall.SIGUSR2: "SIGUSR2"}

func signalName(sig syscall.Signal) string {
	if name, ok := signalNames[sig]; ok {
		return name
	}
	return strconv.Itoa(int(sig))
}

func create(path string, flags int) (*os.File, error) {
	return os.OpenFile(path, flags|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
}

func writeRun(dir string, r Run) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".run.json.tmp")
	_ = os.Remove(tmp)
	f, err := create(tmp, os.O_WRONLY)
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "run.json"))
}

// locked reports whether a recorder still holds the run's lock.
func locked(dir string) bool {
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	return errors.Is(syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB), syscall.EWOULDBLOCK)
}

// prune removes finished runs older than AGENT_TRAIL_RUNS_KEEP_DAYS (default
// 14) days.
func prune(runs string, now time.Time) {
	days := keepDays
	if n, err := strconv.Atoi(os.Getenv("AGENT_TRAIL_RUNS_KEEP_DAYS")); err == nil && n > 0 {
		days = n
	}
	entries, err := os.ReadDir(runs)
	if err != nil {
		return
	}
	for _, entry := range entries {
		stamp, _, ok := strings.Cut(entry.Name(), "-")
		started, err := time.Parse(idLayout, stamp)
		if !ok || err != nil || !entry.IsDir() || now.Sub(started) < time.Duration(days)*24*time.Hour {
			continue
		}
		dir := filepath.Join(runs, entry.Name())
		if !locked(dir) {
			_ = os.RemoveAll(dir)
		}
	}
}

var forwarded = []os.Signal{syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGUSR1, syscall.SIGUSR2}

// wait forwards the caught signals to the started command, or to its process
// group when it leads one, until it exits.
func wait(cmd *exec.Cmd, group bool, signals <-chan os.Signal) (syscall.WaitStatus, error) {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case sig := <-signals:
			if !group || syscall.Kill(-cmd.Process.Pid, sig.(syscall.Signal)) != nil {
				_ = cmd.Process.Signal(sig)
			}
		case err := <-done:
			return cmd.ProcessState.Sys().(syscall.WaitStatus), err
		}
	}
}

// reraise ends this process with the signal that ended the command.
func reraise(sig syscall.Signal) int {
	signal.Reset(sig)
	if syscall.Kill(os.Getpid(), sig) == nil {
		// Allow the runtime to deliver the signal before the fallback exit.
		time.Sleep(time.Second)
	}
	return 128 + int(sig)
}

// capped appends to the log until max bytes, from any number of goroutines.
type capped struct {
	mu     sync.Mutex
	f      *os.File
	n, max int64
	cut    bool
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := min(int64(len(p)), max(c.max-c.n, 0))
	if k > 0 {
		_, _ = c.f.Write(p[:k])
		c.n += k
	}
	if k < int64(len(p)) {
		c.cut = true
	}
	return len(p), nil
}

func (c *capped) truncated() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cut
}

type runIO interface {
	start(cmd *exec.Cmd) error
	finish()
}

// stream copies one output of the command to where it would have gone and
// to the log.
type stream struct {
	src, dst *os.File
	err      error // why copying stopped
	done     chan struct{}
}

func forward(src, dst *os.File, log io.Writer) *stream {
	s := &stream{src: src, dst: dst, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				_, _ = log.Write(buf[:n])
				if _, werr := dst.Write(buf[:n]); werr != nil {
					// Closing the source gives the command EPIPE or SIGPIPE, as
					// it would have had without the recorder.
					s.err = werr
					src.Close()
					return
				}
			}
			if err != nil {
				s.err = err
				return
			}
		}
	}()
	return s
}

// settle waits briefly for the streams to end after the command exits. A
// stream still open is held by a process the command left behind, such as a
// server started in the background; a detached drainer keeps forwarding it
// so that process keeps its output, as it would without the recorder.
func settle(log *capped, streams ...*stream) {
	deadline := time.Now().Add(drainGrace)
	var open []*stream
	for _, s := range streams {
		_ = s.src.SetReadDeadline(deadline)
		<-s.done
		if errors.Is(s.err, os.ErrDeadlineExceeded) {
			_ = s.src.SetReadDeadline(time.Time{})
			open = append(open, s)
		} else {
			s.src.Close()
		}
	}
	if len(open) == 0 {
		return
	}
	self, err := os.Executable()
	if err != nil {
		return
	}
	log.mu.Lock()
	limit := log.max - log.n
	log.mu.Unlock()
	drainer := exec.Command(self, "drain", strconv.FormatInt(max(limit, 0), 10), strconv.Itoa(len(open)))
	drainer.Args[0] = "agent-trail"
	drainer.ExtraFiles = []*os.File{log.f}
	for _, s := range open {
		drainer.ExtraFiles = append(drainer.ExtraFiles, s.src, s.dst)
	}
	drainer.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if drainer.Start() == nil {
		_ = drainer.Process.Release()
	}
}

// drain is the detached drainer started by settle: fd 3 is the log and the
// following descriptors are source and destination pairs.
func drain(args []string) {
	if len(args) != 2 {
		os.Exit(2)
	}
	limit, err1 := strconv.ParseInt(args[0], 10, 64)
	pairs, err2 := strconv.Atoi(args[1])
	if err1 != nil || err2 != nil || pairs < 1 {
		os.Exit(2)
	}
	signal.Ignore(syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT)
	log := &capped{f: os.NewFile(3, "log"), max: limit}
	streams := make([]*stream, pairs)
	for i := range streams {
		fd := uintptr(4 + 2*i)
		streams[i] = forward(os.NewFile(fd, "src"), os.NewFile(fd+1, "dst"), log)
	}
	for _, s := range streams {
		<-s.done
	}
}

type pipeIO struct {
	log     *capped
	group   bool
	streams []*stream
}

func (p *pipeIO) start(cmd *exec.Cmd) error {
	outR, outW, err := os.Pipe()
	if err != nil {
		return err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, outW, errW
	if p.group {
		// Outside its caller's process group, the command would outlive a
		// SIGKILL sent to that group; this keeps it from doing so.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	}
	err = cmd.Start()
	outW.Close()
	errW.Close()
	if err != nil {
		outR.Close()
		errR.Close()
		return err
	}
	p.streams = []*stream{forward(outR, os.Stdout, p.log), forward(errR, os.Stderr, p.log)}
	return nil
}

func (p *pipeIO) finish() { settle(p.log, p.streams...) }

type ptyIO struct {
	log    *capped
	master *os.File
	out    *stream
	saved  *syscall.Termios // the caller's terminal mode, restored at the end
	winch  chan os.Signal
}

func (p *ptyIO) start(cmd *exec.Cmd) error {
	master, slave, err := openPTY()
	if err != nil {
		return err
	}
	defer slave.Close()
	p.master = master
	interactive := isTerminal(0) && foreground(0)
	ws := winsize{Row: 24, Col: 80}
	if interactive {
		p.saved, _ = getTermios(0)
		if p.saved != nil {
			saved := *p.saved
			_ = control(slave, func(fd uintptr) error { return setTermios(fd, &saved) })
		}
		if w, ok := getWinsize(0); ok {
			ws = w
		}
	} else {
		// Nobody types here: do not echo input into the output, and keep
		// line endings as the command writes them.
		_ = control(slave, func(fd uintptr) error {
			t, err := getTermios(fd)
			if err != nil {
				return err
			}
			t.Lflag &^= syscall.ECHO
			t.Oflag &^= syscall.ONLCR
			return setTermios(fd, t)
		})
		if w, ok := getWinsize(1); ok {
			ws = w
		}
	}
	setWinsize(master, ws)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		master.Close()
		return err
	}
	if interactive && p.saved != nil {
		_ = setTermios(0, makeRaw(*p.saved))
		p.winch = make(chan os.Signal, 1)
		signal.Notify(p.winch, syscall.SIGWINCH)
		go func() {
			for range p.winch {
				if w, ok := getWinsize(0); ok {
					setWinsize(master, w)
				}
			}
		}()
	}
	go func() {
		_, _ = io.Copy(master, os.Stdin)
		if !interactive {
			_, _ = master.Write([]byte{4}) // End of input for a reader in canonical mode.
		}
	}()
	p.out = forward(master, os.Stdout, p.log)
	return nil
}

func (p *ptyIO) finish() {
	settle(p.log, p.out)
	if p.winch != nil {
		signal.Stop(p.winch)
	}
	if p.saved != nil {
		_ = setTermios(0, p.saved)
	}
}
