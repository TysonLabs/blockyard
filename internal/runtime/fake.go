package runtime

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Fake is an in-memory Runtime for tests. The zero value is not usable; call
// NewFake.
type Fake struct {
	mu         sync.Mutex
	containers map[string]*fakeContainer
	volumes    map[string]bool
	images     map[string]bool

	// Down makes every call fail with ErrUnavailable.
	Down bool
	// RunErr, when set, is returned by Run.
	RunErr error
	// PullErr, when set, is returned by EnsureImage for an absent image.
	PullErr error
	// Hold, when set, blocks Run and Stop until it is closed.
	Hold chan struct{}
	// Calls records each operation as "op name".
	Calls []string
}

type fakeContainer struct {
	spec     Spec
	running  bool
	health   string
	exit     int
	logs     []string
	stamps   []time.Time
	started  time.Time
	restarts int
}

// NewFake returns an empty fake runtime.
func NewFake() *Fake {
	return &Fake{containers: map[string]*fakeContainer{}, volumes: map[string]bool{}, images: map[string]bool{}}
}

func (f *Fake) enter(call string) (chan struct{}, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, call)
	if f.Down {
		return nil, ErrUnavailable
	}
	return f.Hold, nil
}

func wait(ctx context.Context, hold chan struct{}) error {
	if hold == nil {
		return nil
	}
	select {
	case <-hold:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Set changes the fake's switches under its lock.
func (f *Fake) Set(fn func(f *Fake)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *Fake) Ping(ctx context.Context) error {
	_, err := f.enter("ping")
	return err
}

func (f *Fake) EnsureImage(ctx context.Context, image string) error {
	if _, err := f.enter("image " + image); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.images[image] {
		return nil
	}
	if f.PullErr != nil {
		return f.PullErr
	}
	f.images[image] = true
	return nil
}

func (f *Fake) Run(ctx context.Context, spec Spec) error {
	hold, err := f.enter("run " + spec.Name)
	if err != nil {
		return err
	}
	if err := wait(ctx, hold); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.RunErr != nil {
		return f.RunErr
	}
	if !f.images[spec.Image] {
		return errors.New("fake: image not present")
	}
	if f.containers[spec.Name] != nil {
		return errors.New("fake: container name already in use")
	}
	for _, c := range f.containers {
		if !c.running {
			continue
		}
		for _, p := range c.spec.Ports {
			for _, q := range spec.Ports {
				if p.Host == q.Host && p.Proto == q.Proto {
					return errors.New("fake: host port already in use")
				}
			}
		}
	}
	if spec.Volume != "" {
		f.volumes[spec.Volume] = true
	}
	f.containers[spec.Name] = &fakeContainer{spec: spec, running: true, health: "starting", started: time.Now(),
		logs: []string{"[init] Starting the Minecraft server..."}, stamps: []time.Time{time.Now()}}
	return nil
}

func (f *Fake) Stop(ctx context.Context, name string, timeout time.Duration) error {
	hold, err := f.enter("stop " + name)
	if err != nil {
		return err
	}
	if err := wait(ctx, hold); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.containers, name)
	return nil
}

func (f *Fake) State(ctx context.Context, name string) (State, error) {
	if _, err := f.enter("state " + name); err != nil {
		return State{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.containers[name]
	if c == nil {
		return State{}, nil
	}
	st := State{Exists: true, Running: c.running, ExitCode: c.exit, StartedAt: c.started, Restarts: c.restarts}
	if c.running {
		st.Health = c.health
	}
	return st, nil
}

func (f *Fake) Logs(ctx context.Context, name string, tail int) ([]string, error) {
	if _, err := f.enter("logs " + name); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.containers[name]
	if c == nil {
		return nil, nil
	}
	lines := append([]string(nil), c.logs...)
	if len(lines) > tail {
		lines = lines[len(lines)-tail:]
	}
	return lines, nil
}

func (f *Fake) RemoveVolume(ctx context.Context, name string) error {
	if _, err := f.enter("rmvolume " + name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.containers {
		if c.spec.Volume == name {
			return errors.New("fake: volume is in use")
		}
	}
	delete(f.volumes, name)
	return nil
}

// Container returns the spec of a container and whether it runs.
func (f *Fake) Container(name string) (spec Spec, running, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.containers[name]
	if c == nil {
		return Spec{}, false, false
	}
	return c.spec, c.running, true
}

// HasVolume reports whether a volume exists.
func (f *Fake) HasVolume(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.volumes[name]
}

// SetHealth sets a running container's health.
func (f *Fake) SetHealth(name, health string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.containers[name]; c != nil {
		c.health = health
	}
}

// Crash marks a container as exited with the given code.
func (f *Fake) Crash(name string, code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.containers[name]; c != nil {
		c.running, c.exit = false, code
	}
}

// SetRestarts sets how often the runtime restarted a container.
func (f *Fake) SetRestarts(name string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.containers[name]; c != nil {
		c.restarts = n
	}
}

// AddLog appends a line to a container's log.
func (f *Fake) AddLog(name, line string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.containers[name]; c != nil {
		c.logs = append(c.logs, line)
		c.stamps = append(c.stamps, time.Now())
	}
}

// AddLogAt appends a line with a given time.
func (f *Fake) AddLogAt(name string, at time.Time, line string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.containers[name]; c != nil {
		c.logs = append(c.logs, line)
		c.stamps = append(c.stamps, at)
	}
}

// Halt stops a container and keeps it.
func (f *Fake) Halt(ctx context.Context, name string, timeout time.Duration) error {
	hold, err := f.enter("halt " + name)
	if err != nil {
		return err
	}
	if err := wait(ctx, hold); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.containers[name]; c != nil {
		c.running = false
		c.logs = append(c.logs, "[init] Stopped")
		c.stamps = append(c.stamps, time.Now())
	}
	return nil
}

// LogsSince replays the stored lines, and with follow waits for new ones.
func (f *Fake) LogsSince(ctx context.Context, name string, since time.Time, follow bool, fn func(LogLine) error) error {
	if _, err := f.enter("logssince " + name); err != nil {
		return err
	}
	next := 0
	var seen *fakeContainer
	for {
		f.mu.Lock()
		if f.Down {
			f.mu.Unlock()
			return ErrUnavailable
		}
		c := f.containers[name]
		if c != seen {
			seen, next = c, 0 // a replaced container starts a new log
		}
		var batch []LogLine
		if c != nil {
			for ; next < len(c.logs); next++ {
				if !c.stamps[next].Before(since) {
					batch = append(batch, LogLine{At: c.stamps[next], Text: c.logs[next]})
				}
			}
		}
		f.mu.Unlock()
		for _, l := range batch {
			if err := fn(l); err != nil {
				return err
			}
		}
		if c == nil || !follow {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// RunningCount is how many containers run.
func (f *Fake) RunningCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.containers {
		if c.running {
			n++
		}
	}
	return n
}
