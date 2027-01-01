package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/logging"
)

const (
	defaultBackoffMin   = 500 * time.Millisecond
	defaultBackoffMax   = 30 * time.Second
	defaultBackoffReset = 60 * time.Second
	defaultStopGrace    = 10 * time.Second
	maxLogLine          = 1 << 20
	// waitDelay bounds how long Wait lingers for output pipes after the
	// process exits; a grandchild holding them open must not delay a restart.
	waitDelay = 2 * time.Second
)

// ProcessOptions configures a managed plugin process.
type ProcessOptions struct {
	Name, Path, SocketPath, CoreURL, Token string
	Env                                    map[string]string // extra env (e.g. KIGUMI_CONFIG)
	Logger                                 *slog.Logger
	OnStart                                func() // called after each (re)start once the process is spawned
	// OnStartFailed, when set, hears each start that failed, such as for a
	// missing executable, and has Start keep trying with the backoff
	// rather than give up.
	OnStartFailed func(error)
	OnExit        func() // called each time the process ended and is to start again, before the wait

	// Zero values default to 500ms / 30s / 60s / 10s.
	BackoffMin, BackoffMax, BackoffReset, StopGrace time.Duration
}

// Process supervises one managed plugin child process: it spawns it, captures
// its output, restarts it with backoff when it exits, and stops it gracefully.
type Process struct {
	opts   ProcessOptions
	logger *slog.Logger

	mu       sync.Mutex
	setEnv   map[string]string
	started  bool
	child    *child
	restarts int
	startErr error // why the last start failed, nil once one worked
	// requested says Restart ended the child, so the next start is at
	// once rather than after the backoff of a crash.
	requested bool

	stopOnce sync.Once
	stopCh   chan struct{}
	done     chan struct{} // closed when supervision has fully ended

	// wake ends the wait before the next start; see StartNow.
	wake chan struct{}

	afterGroupKill func(pid int) // test hook: runs after the exit group kill, before reaping
}

// child is one spawned OS process plus its log readers.
type child struct {
	cmd     *exec.Cmd
	started time.Time
	exited  chan struct{} // closed after logs are drained and the process is reaped
	// lifeline is the other end of the plugin's standard input. Nothing is
	// written to it: it closes when core ends, however it does, which tells
	// the plugin to stop (KIGUMI_STOP_WITH_STDIN).
	lifeline *os.File

	// mu orders group signals against reaping: dead is set before the leader
	// is reaped, and no group signal is sent once it is set.
	mu   sync.Mutex
	dead bool
}

// signalGroup sends sig to the child's process group unless the leader may
// already be reaped. A leader that is still a zombie keeps its pid reserved,
// and with it the group id, so the signal cannot reach a reused group.
func (c *child) signalGroup(sig syscall.Signal) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.dead {
		syscall.Kill(-c.cmd.Process.Pid, sig)
	}
}

// markDead stops further group signals; with kill set it first SIGKILLs the
// group, which the caller must only do while the leader is unreaped.
func (c *child) markDead(kill bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if kill && !c.dead {
		syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
	}
	c.dead = true
}

// waitidWarn reports once that exits cannot be observed without reaping.
var waitidWarn sync.Once

// NewProcess returns an unstarted supervisor.
func NewProcess(opts ProcessOptions) *Process {
	if opts.BackoffMin <= 0 {
		opts.BackoffMin = defaultBackoffMin
	}
	if opts.BackoffMax <= 0 {
		opts.BackoffMax = defaultBackoffMax
	}
	if opts.BackoffReset <= 0 {
		opts.BackoffReset = defaultBackoffReset
	}
	if opts.StopGrace <= 0 {
		opts.StopGrace = defaultStopGrace
	}
	lg := opts.Logger
	if lg == nil {
		lg = slog.New(slog.DiscardHandler)
	}
	return &Process{
		opts:   opts,
		logger: lg.With("plugin", opts.Name),
		setEnv: map[string]string{},
		stopCh: make(chan struct{}),
		done:   make(chan struct{}),
		wake:   make(chan struct{}, 1),
	}
}

// SetEnv sets an environment variable that applies on the next (re)start and
// overrides ProcessOptions.Env.
func (p *Process) SetEnv(key, value string) {
	p.mu.Lock()
	p.setEnv[key] = value
	p.mu.Unlock()
}

// Restarts returns how many times the process has been restarted.
func (p *Process) Restarts() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.restarts
}

// StartError is why the latest start failed, or nil when it did not.
func (p *Process) StartError() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.startErr
}

// Running reports whether a child process is currently alive.
func (p *Process) Running() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.child != nil
}

// current returns the live child, or nil when none is alive.
func (p *Process) current() *child {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.child
}

// PID is the current child's pid, or 0 when none is alive.
func (p *Process) PID() int { return p.pid() }

// pid returns the current child's pid, or 0 when none is alive.
func (p *Process) pid() int {
	if c := p.current(); c != nil {
		return c.cmd.Process.Pid
	}
	return 0
}

// Start spawns the process and begins supervision. ctx only bounds the first
// spawn; supervision continues until Stop.
func (p *Process) Start(ctx context.Context) error {
	p.mu.Lock()
	if p.started {
		p.mu.Unlock()
		return errors.New("process already started")
	}
	p.started = true
	p.mu.Unlock()

	if err := ctx.Err(); err != nil {
		close(p.done)
		return err
	}
	c, err := p.spawn()
	if err != nil && p.opts.OnStartFailed != nil {
		p.opts.OnStartFailed(err)
		go p.supervise(nil)
		return nil
	}
	if err != nil {
		close(p.done)
		return err
	}
	if p.opts.OnStart != nil {
		p.opts.OnStart()
	}
	go p.supervise(c)
	return nil
}

// Stop sends SIGTERM to the process group, SIGKILL after the grace period, and
// prevents further restarts. It is idempotent and a no-op before Start. If ctx
// ends first, Stop kills the process group at once and returns ctx's error.
func (p *Process) Stop(ctx context.Context) error {
	p.mu.Lock()
	started := p.started
	p.mu.Unlock()
	if !started {
		return nil
	}
	p.stopOnce.Do(func() { close(p.stopCh) })
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		if c := p.current(); c != nil {
			c.signalGroup(syscall.SIGKILL)
		}
		return fmt.Errorf("stop plugin %s: %w", p.opts.Name, ctx.Err())
	}
}

// Kill ends the running process, as core does with one that stopped
// answering its health checks: SIGTERM, then SIGKILL after the grace
// period. The supervisor starts it again, as after any exit.
func (p *Process) Kill() {
	if c := p.current(); c != nil {
		go p.terminate(c)
	}
}

// Restart ends the child gracefully, as Stop would, and starts it again at
// once, from its executable as it is now, so a rebuilt binary runs. It
// reports false when no child is running to restart.
func (p *Process) Restart() bool {
	c := p.current()
	if c == nil {
		return false
	}
	p.mu.Lock()
	p.requested = true
	p.mu.Unlock()
	go p.terminate(c)
	return true
}

// StartNow has a process that is waiting for its next start, after it
// crashed or could not start, start at once: its program was built again.
func (p *Process) StartNow() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// inheritedEnv names the variables of core's environment a managed plugin
// receives; LC_* is allowed as a prefix. Everything else stays with core, so
// a plugin only sees the secrets configured for it.
var inheritedEnv = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LANG": true, "TZ": true,
	"TMPDIR": true, "SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
}

func (p *Process) environ() []string {
	managed := map[string]string{
		"KIGUMI_PLUGIN_NAME": p.opts.Name,
		"KIGUMI_LISTEN":      "unix:" + p.opts.SocketPath,
		"KIGUMI_CORE":        p.opts.CoreURL,
		"KIGUMI_TOKEN":       p.opts.Token,
		// Its standard input closes when core is gone: see child.lifeline.
		"KIGUMI_STOP_WITH_STDIN": "true",
	}
	override := map[string]string{}
	for _, m := range []map[string]string{managed, p.opts.Env} {
		for k, v := range m {
			override[k] = v
		}
	}
	p.mu.Lock()
	for k, v := range p.setEnv {
		override[k] = v
	}
	p.mu.Unlock()

	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if _, ok := override[k]; !ok && (inheritedEnv[k] || strings.HasPrefix(k, "LC_")) {
			env = append(env, kv)
		}
	}
	for k, v := range override {
		env = append(env, k+"="+v)
	}
	return env
}

func (p *Process) spawn() (*child, error) {
	c, err := p.spawnChild()
	p.mu.Lock()
	p.startErr = err
	p.mu.Unlock()
	return c, err
}

func (p *Process) spawnChild() (*child, error) {
	if p.opts.SocketPath != "" {
		if err := os.Remove(p.opts.SocketPath); err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("remove stale socket: %w", err)
		}
	}
	cmd := exec.Command(p.opts.Path)
	cmd.Env = p.environ()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = waitDelay
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	cmd.Stdout, cmd.Stderr = outW, errW
	stdin, lifeline, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("start plugin %s: %w", p.opts.Name, err)
	}
	cmd.Stdin = stdin
	err = startChild(cmd)
	stdin.Close() // the plugin has its own
	if err != nil {
		lifeline.Close()
		outW.Close()
		errW.Close()
		return nil, fmt.Errorf("start plugin %s: %w", p.opts.Name, err)
	}
	c := &child{cmd: cmd, started: time.Now(), exited: make(chan struct{}), lifeline: lifeline}

	var logs sync.WaitGroup
	logs.Add(2)
	go p.pump(&logs, outR, false)
	go p.pump(&logs, errR, true)
	go func() {
		// Nothing in the plugin's group may outlive it, but once the leader is
		// reaped its group id can be reused even while grandchildren run, so
		// the group is killed while the exited leader is still a zombie.
		pid := cmd.Process.Pid
		if err := waitExited(pid); err != nil {
			waitidWarn.Do(func() {
				p.logger.Warn("cannot observe plugin exit without reaping; grandchildren may outlive plugins", "error", err)
			})
			// Without that observation the group cannot be signalled safely
			// after Wait; terminate's signals can still race the reap here.
			cmd.Wait()
			c.markDead(false)
		} else {
			c.markDead(true)
			if p.afterGroupKill != nil {
				p.afterGroupKill(pid)
			}
			// Wait reaps the leader and returns once its output has been copied,
			// or waitDelay later if a grandchild outside the group holds the pipes.
			cmd.Wait()
		}
		c.lifeline.Close()
		outW.Close()
		errW.Close()
		logs.Wait()
		p.mu.Lock()
		if p.child == c {
			p.child = nil
		}
		p.mu.Unlock()
		close(c.exited)
	}()

	p.mu.Lock()
	p.child = c
	p.mu.Unlock()
	return c, nil
}

// pump logs each line of a plugin's output at INFO. A stderr line that is a
// JSON object is logged as the record it is: at its "level", with its "msg"
// and its other fields.
func (p *Process) pump(wg *sync.WaitGroup, r io.Reader, stderr bool) {
	defer wg.Done()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), maxLogLine)
	ctx := logging.PluginLine(context.Background(), p.opts.Name)
	for sc.Scan() {
		level, msg, attrs := slog.LevelInfo, sc.Text(), []slog.Attr(nil)
		if stderr {
			level, msg, attrs = logLine(sc.Text())
		}
		p.logger.LogAttrs(ctx, level, msg, attrs...)
	}
	if err := sc.Err(); err != nil {
		p.logger.Warn("plugin log capture stopped", "error", err)
		io.Copy(io.Discard, r) // keep draining so the child never blocks on a full pipe
	}
}

// logLine reads a plugin's log line. A JSON object gives its level (DEBUG,
// INFO, WARN or ERROR, any case; INFO otherwise), its msg and its other
// fields, in order. Its time is dropped, as core stamps the record, and a
// field named plugin, which core sets, is kept as plugin_field. Any other
// line is its text, at INFO.
func logLine(line string) (slog.Level, string, []slog.Attr) {
	plain := func() (slog.Level, string, []slog.Attr) { return slog.LevelInfo, line, nil }
	if !strings.HasPrefix(line, "{") {
		return plain()
	}
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return plain()
	}
	level, msg := slog.LevelInfo, ""
	var attrs []slog.Attr
	for dec.More() {
		t, err := dec.Token()
		key, ok := t.(string)
		if err != nil || !ok {
			return plain()
		}
		var v any
		if err := dec.Decode(&v); err != nil {
			return plain()
		}
		s, isString := v.(string)
		switch key {
		case "level":
			var lv slog.Level
			if isString && lv.UnmarshalText([]byte(s)) == nil {
				level = lv
			}
			continue
		case "msg":
			if isString {
				msg = s
				continue
			}
		case "time":
			continue
		case "plugin":
			key = "plugin_field"
		}
		attrs = append(attrs, slog.Any(key, v))
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') || dec.More() {
		return plain()
	}
	if _, err := dec.Token(); err != io.EOF {
		return plain()
	}
	return level, msg, attrs
}

// supervise runs until Stop, restarting the child whenever it exits. A nil
// c is a first start that failed.
func (p *Process) supervise(c *child) {
	defer close(p.done)
	backoff := p.opts.BackoffMin
	for {
		requested := false
		if c != nil {
			select {
			case <-p.stopCh:
				p.terminate(c)
				return
			case <-c.exited:
			}
			if time.Since(c.started) >= p.opts.BackoffReset {
				backoff = p.opts.BackoffMin
			}
			p.mu.Lock()
			requested = p.requested
			p.requested = false
			p.mu.Unlock()
			if p.opts.OnExit != nil {
				p.opts.OnExit()
			}
		}
		select {
		case <-p.wake: // from before this exit
		default:
		}
		wait := backoff
		switch {
		case requested:
			wait = 0 // asked for, not a crash: no backoff, and none added
			p.logger.Info("plugin restarting, as asked")
		case c != nil:
			p.logger.Warn("plugin exited, restarting", "backoff", backoff)
		}

		for {
			t := time.NewTimer(wait)
			select {
			case <-p.stopCh:
				t.Stop()
				return
			case <-t.C:
			case <-p.wake:
				t.Stop()
				backoff = p.opts.BackoffMin
			}
			if wait = backoff; !requested {
				backoff = min(backoff*2, p.opts.BackoffMax)
			}
			requested = false // a failed spawn backs off as any
			next, err := p.spawn()
			if err != nil {
				p.logger.Error("plugin start failed", "error", err)
				if p.opts.OnStartFailed != nil {
					p.opts.OnStartFailed(err)
				}
				continue
			}
			if c != nil { // else its first start
				p.mu.Lock()
				p.restarts++
				p.mu.Unlock()
			}
			c = next
			if p.opts.OnStart != nil {
				p.opts.OnStart()
			}
			break
		}
	}
}

// terminate stops the child's process group: SIGTERM, then SIGKILL after grace.
func (p *Process) terminate(c *child) {
	select {
	case <-c.exited:
		return
	default:
	}
	c.signalGroup(syscall.SIGTERM)
	// A stopped process, as one frozen with SIGSTOP or held in a
	// debugger, acts on SIGTERM only once continued, as a shell's kill
	// does for a stopped job: else it waits out the whole grace.
	c.signalGroup(syscall.SIGCONT)
	t := time.NewTimer(p.opts.StopGrace)
	defer t.Stop()
	select {
	case <-c.exited:
		return
	case <-t.C:
	}
	p.logger.Warn("plugin ignored SIGTERM, killing", "grace", p.opts.StopGrace)
	c.signalGroup(syscall.SIGKILL)
	<-c.exited
}
