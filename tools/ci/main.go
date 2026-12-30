// Command ci runs the jobs of a repository's CI on this machine, as GitHub
// does: each in a new clone of kigumi and kigumi-plugins, with empty data, a
// PostgreSQL of its own and as many CPUs as a runner has. It reads them from
// .github/workflows/ci.yml, so what runs here is what runs there. What isn't
// committed yet is part of the clone.
//
//	go run ./tools/ci                        every job
//	go run ./tools/ci checks smoke           some, by their id in ci.yml
//	go run ./tools/ci -C ../kigumi-plugins   the other repository's
//
// Both repositories have it as make ci. It works in kigumi-ci in the user's
// cache folder, always in the same place, so Go finds what it built before.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// runnerCPUs is how many CPUs GitHub's Linux runners have. A faster machine
// hides what is too slow there.
const runnerCPUs = 4

// sinceExpression is the commit before the changes, as ci.yml asks for it.
const sinceExpression = "github.event.pull_request.base.sha || github.event.before"

// kept are the variables a job gets from here; the rest, such as GOWORK or a
// token, would make it another run than CI's.
var kept = []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "TERM", "TMPDIR", "XDG_RUNTIME_DIR", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME",
	"DOCKER_HOST", "CONTAINER_HOST", "DBUS_SESSION_BUS_ADDRESS", "GOPATH", "GOCACHE", "GOMODCACHE", "GOPROXY", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"}

func main() {
	repo := flag.String("C", ".", "the repository whose CI to run")
	with := flag.String("with", "", "the other repository, the folder next to it when empty")
	list := flag.Bool("list", false, "only list the jobs")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *repo, *with, *list, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, "ci:", err)
		os.Exit(1)
	}
}

// source is a repository to clone.
type source struct{ name, dir string }

func run(ctx context.Context, repo, with string, list bool, ids []string) error {
	repos, err := repositories(repo, with)
	if err != nil {
		return err
	}
	since, err := git(repos[0].dir, "merge-base", "origin/main", "HEAD")
	if err != nil {
		return err
	}
	jobs, err := readJobs(filepath.Join(repos[0].dir, ".github/workflows/ci.yml"), map[string]string{
		sinceExpression: since,
	})
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !slices.ContainsFunc(jobs, func(j job) bool { return j.id == id }) {
			return fmt.Errorf("ci.yml has no job %s", id)
		}
	}
	jobs = slices.DeleteFunc(jobs, func(j job) bool { return len(ids) > 0 && !slices.Contains(ids, j.id) })
	if list {
		for _, j := range jobs {
			fmt.Println(j.name)
		}
		return nil
	}
	for _, r := range repos {
		fmt.Println("ci:", r.describe())
	}

	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	b := &bench{root: filepath.Join(cache, "kigumi-ci"), repos: repos}
	if b.engine, err = exec.LookPath("podman"); err != nil {
		if b.engine, err = exec.LookPath("docker"); err != nil {
			return errors.New("needs podman or docker")
		}
	}
	if err := os.MkdirAll(b.root, 0o755); err != nil {
		return err
	}
	lock, err := os.Create(filepath.Join(b.root, "lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errors.New("another run is going on")
	}
	return b.all(ctx, jobs)
}

// repositories are the one at dir and the other, whose names CI's steps use.
func repositories(dir, with string) ([]source, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	names := []string{"kigumi", "kigumi-plugins"}
	if _, err := os.Stat(filepath.Join(dir, "cmd/kigumi")); err != nil {
		slices.Reverse(names)
	}
	if with == "" {
		with = filepath.Join(filepath.Dir(dir), names[1])
	}
	if with, err = filepath.Abs(with); err != nil {
		return nil, err
	}
	out := []source{{names[0], dir}, {names[1], with}}
	for _, r := range out {
		if _, err := os.Stat(filepath.Join(r.dir, ".github/workflows/ci.yml")); err != nil {
			return nil, fmt.Errorf("%s is not at %s", r.name, r.dir)
		}
	}
	return out, nil
}

// describe says what of the repository is tested. CI takes the other
// repository from its main on GitHub, so what isn't there yet matters.
func (r source) describe() string {
	s, _ := git(r.dir, "log", "-1", "--format=%h %s")
	if changed, _ := git(r.dir, "status", "--porcelain"); changed != "" {
		s += ", with changes that aren't committed"
	}
	if n, err := git(r.dir, "rev-list", "--count", "origin/main..HEAD"); err == nil && n != "0" {
		s += ", " + n + " not on GitHub's main yet"
	}
	return r.name + " " + s
}

// clone makes a clone of r in dir, with what isn't committed as one more
// commit: checks read the files git knows.
func (r source) clone(dir string) error {
	if _, err := git(".", "clone", "-q", "--single-branch", r.dir, dir); err != nil {
		return err
	}
	changes, err := exec.Command("git", "-C", r.dir, "diff", "--binary", "HEAD").Output()
	if err != nil {
		return err
	}
	if len(changes) > 0 {
		cmd := exec.Command("git", "-C", dir, "apply", "--binary", "-")
		cmd.Stdin = bytes.NewReader(changes)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git apply: %s", out)
		}
	}
	names, err := git(r.dir, "ls-files", "-o", "--exclude-standard", "-z")
	if err != nil {
		return err
	}
	for name := range strings.SplitSeq(strings.Trim(names, "\x00"), "\x00") {
		if name == "" {
			continue
		}
		if err := copyFile(filepath.Join(r.dir, name), filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	if s, err := git(dir, "status", "--porcelain"); err != nil || s == "" {
		return err
	}
	if _, err := git(dir, "add", "-A"); err != nil {
		return err
	}
	_, err = git(dir, "-c", "user.name=ci", "-c", "user.email=ci@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "--no-verify", "-m", "What isn't committed yet\n\nChangelog: none")
	return err
}

func copyFile(from, to string) error {
	info, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(from)
		if err != nil {
			return err
		}
		return os.Symlink(target, to)
	}
	b, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return os.WriteFile(to, b, info.Mode().Perm())
}

func git(dir string, args ...string) (string, error) {
	var errs bytes.Buffer
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Stderr = &errs
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s in %s: %s", args[0], dir, strings.TrimSpace(errs.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

type bench struct {
	root, engine string
	repos        []source
	demo         sync.Mutex // the demo's ports are taken by one at a time
	out          sync.Mutex
}

// all runs jobs, as many at once as the machine has runners' CPUs for, and
// then alone those that measure how fast kigumi is.
func (b *bench) all(ctx context.Context, jobs []job) error {
	var failed []string
	at := func(slots int, jobs []job) {
		next := make(chan job)
		var wg sync.WaitGroup
		for slot := range slots {
			wg.Go(func() {
				for j := range next {
					if !b.one(ctx, slot, j) {
						b.out.Lock()
						failed = append(failed, j.name)
						b.out.Unlock()
					}
				}
			})
		}
		for _, j := range jobs {
			next <- j
		}
		close(next)
		wg.Wait()
	}
	measures := func(j job) bool { return j.makes("load") }
	alone := slices.DeleteFunc(slices.Clone(jobs), func(j job) bool { return !measures(j) })
	t := time.Now()
	at(max(1, min(2, runtime.NumCPU()/runnerCPUs)), slices.DeleteFunc(slices.Clone(jobs), measures))
	at(1, alone)
	if err := ctx.Err(); err != nil {
		return errors.New("stopped")
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d of %d jobs failed: %s. Their logs are in %s", len(failed), len(jobs), strings.Join(failed, ", "), filepath.Join(b.root, "logs"))
	}
	fmt.Printf("ci: all %d jobs passed in %s\n", len(jobs), time.Since(t).Round(time.Second))
	return nil
}

func (b *bench) say(format string, args ...any) {
	b.out.Lock()
	defer b.out.Unlock()
	fmt.Printf(format+"\n", args...)
}

// one runs j in the folder and on the CPUs of slot.
func (b *bench) one(ctx context.Context, slot int, j job) bool {
	if j.makes("smoke") {
		b.demo.Lock()
		defer b.demo.Unlock()
	}
	if ctx.Err() != nil {
		return false
	}
	b.say("ci: %s ...", j.name)
	file := filepath.Join(b.root, "logs", strings.NewReplacer(" ", "-", "/", "-").Replace(b.repos[0].name+"-"+j.name)+".log")
	t := time.Now()
	err := b.logged(ctx, slot, j, file)
	took := time.Since(t).Round(time.Second)
	if err == nil {
		b.say("ci: %s: ok in %s", j.name, took)
		return true
	}
	b.say("ci: %s: FAILED after %s: %v\n%s\n    all of it: %s", j.name, took, err, tail(file, 25), file)
	return false
}

func (b *bench) logged(ctx context.Context, slot int, j job, file string) (err error) {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	log, err := os.Create(file)
	if err != nil {
		return err
	}
	defer log.Close()
	dir := filepath.Join(b.root, "slot"+strconv.Itoa(slot))
	if err := removeAll(dir); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "tmp")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	for _, r := range b.repos {
		if err := r.clone(filepath.Join(dir, r.name)); err != nil {
			return err
		}
	}
	env := []string{"CI=true", "GITHUB_OUTPUT=" + filepath.Join(tmp, "output")}
	for _, k := range kept {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	jobEnv := j.env
	for _, s := range j.services {
		port, stop, err := b.serve(ctx, s, log)
		if err != nil {
			return fmt.Errorf("service %s: %w", s.name, err)
		}
		defer stop()
		// On a port that is free here.
		moved := map[string]string{}
		for k, v := range jobEnv {
			moved[k] = strings.ReplaceAll(v, "127.0.0.1:"+s.port, "127.0.0.1:"+port)
		}
		jobEnv = moved
	}
	add := func(env []string, more map[string]string) []string {
		env = slices.Clone(env)
		for _, k := range sortedKeys(more) {
			v := more[k]
			if rest, ok := strings.CutPrefix(v, "/tmp/"); ok {
				v = filepath.Join(tmp, rest) // a runner is thrown away, this machine isn't
			}
			env = append(env, k+"="+v)
		}
		return env
	}
	env = add(env, jobEnv)
	for _, s := range j.steps {
		if s.onFailure != (err != nil) {
			continue
		}
		fmt.Fprintf(log, "\n+ %s\n", s.run)
		at := filepath.Join(dir, s.dir)
		if e := command(ctx, slot, at, add(env, s.env), log, s.run); err == nil {
			err = e
		}
	}
	return err
}

// command runs script as a runner's step does, and all it started ends with it.
func command(ctx context.Context, slot int, dir string, env []string, log io.Writer, script string) error {
	args := []string{"bash", "-e", "-c", script}
	if _, err := exec.LookPath("taskset"); err == nil && runtime.NumCPU() > runnerCPUs {
		first := slot * runnerCPUs
		args = append([]string{"taskset", "-c", fmt.Sprintf("%d-%d", first, first+runnerCPUs-1)}, args...)
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 20 * time.Second
	return cmd.Run()
}

// serve starts s in a container, on a free port, and waits until it is ready.
func (b *bench) serve(ctx context.Context, s service, log io.Writer) (port string, stop func(), err error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	_, port, _ = net.SplitHostPort(l.Addr().String())
	l.Close()
	name := "kigumi-ci-" + s.name + "-" + port
	args := []string{"run", "-d", "--rm", "--name", name, "-p", "127.0.0.1:" + port + ":" + s.inside}
	for _, k := range sortedKeys(s.env) {
		args = append(args, "-e", k+"="+s.env[k])
	}
	image := s.image
	if first, _, _ := strings.Cut(image, "/"); !strings.Contains(image, "/") {
		image = "docker.io/library/" + image
	} else if !strings.Contains(first, ".") {
		image = "docker.io/" + image
	}
	stop = func() { _ = exec.Command(b.engine, "rm", "-f", "-v", name).Run() }
	cmd := exec.CommandContext(ctx, b.engine, append(args, image)...)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Run(); err != nil {
		stop()
		return "", nil, err
	}
	for end := time.Now().Add(time.Minute); ; {
		if exec.CommandContext(ctx, b.engine, "exec", name, "sh", "-c", s.health).Run() == nil {
			return port, stop, nil
		}
		if ctx.Err() != nil || time.Now().After(end) {
			stop()
			return "", nil, errors.New("not ready after a minute")
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// removeAll removes dir, also what a tool left without write permission, as
// Go's module cache is.
func removeAll(dir string) error {
	if os.RemoveAll(dir) == nil {
		return nil
	}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if d != nil && d.IsDir() {
			_ = os.Chmod(p, 0o755)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// tail is the last n lines of file.
func tail(file string, n int) string {
	b, err := os.ReadFile(file)
	if err != nil {
		return err.Error()
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	return "    " + strings.Join(lines[max(0, len(lines)-n):], "\n    ")
}
