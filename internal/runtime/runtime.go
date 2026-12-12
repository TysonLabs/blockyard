// Package runtime runs Minecraft servers as containers. Runtime is the small
// surface Blockyard needs; Docker implements it over the Engine API, and Fake
// implements it in memory for tests.
package runtime

import (
	"context"
	"errors"
	"time"
)

// Port publishes a container port on the host.
type Port struct {
	Host      int
	Container int
	Proto     string // "tcp" or "udp"
}

// Spec is everything needed to run one server container.
type Spec struct {
	// Name is the container name. It is also how the container is found
	// again, so it must be stable for a server.
	Name  string
	Image string
	// Env is "KEY=value" pairs. Values are passed to the container as they
	// are: no shell reads them.
	Env    []string
	Labels map[string]string
	// MemoryBytes is the hard memory limit of the container.
	MemoryBytes int64
	Ports       []Port
	// Volume is the named volume mounted at MountPath. It outlives the
	// container.
	Volume    string
	MountPath string
	// StopTimeout is how long a stop waits for the server to save and exit
	// before the container is killed.
	StopTimeout time.Duration
	// Files are copied into the new container, into the directory
	// FilesDir, before it starts. They are not in the volume.
	FilesDir string
	Files    []File
}

// File is a file of the host to copy into a container.
type File struct {
	Name     string // the name inside FilesDir; no directory part
	HostPath string
}

// State is what the runtime knows about a container.
type State struct {
	Exists  bool
	Running bool
	// Health is "", "starting", "healthy" or "unhealthy". Empty means the
	// image has no health check or the container is not running.
	Health    string
	ExitCode  int
	StartedAt time.Time
	// Restarts counts how often the runtime restarted this container after
	// it exited by itself. A new container starts at 0.
	Restarts int
	// Restarting means the container exited and waits to be started again.
	Restarting bool
}

// LogLine is one line of a container's output.
type LogLine struct {
	At   time.Time
	Text string
}

// ErrUnavailable means the container runtime did not answer. The state of
// every container is then unknown, not "stopped".
var ErrUnavailable = errors.New("the container runtime is not answering")

// Runtime is the container operations Blockyard uses. Stop operations are
// safe to repeat when the container is absent.
type Runtime interface {
	// Ping reports whether the runtime answers.
	Ping(ctx context.Context) error
	// EnsureImage pulls the image when the host does not have it.
	EnsureImage(ctx context.Context, image string) error
	// Run creates the volume when needed, then creates and starts the
	// container. Its name must be free; only the server manager removes a
	// previous container, after draining its chat log.
	Run(ctx context.Context, spec Spec) error
	// Stop stops the container, waiting up to timeout for a clean exit, and
	// removes it. The volume stays.
	Stop(ctx context.Context, name string, timeout time.Duration) error
	// State reports on a container. A missing container is a State with
	// Exists false and no error.
	State(ctx context.Context, name string) (State, error)
	// Logs returns up to tail of the newest log lines, oldest first.
	Logs(ctx context.Context, name string, tail int) ([]string, error)
	// Halt stops a container and keeps it, so that its log can still be
	// read. A missing container is not an error.
	Halt(ctx context.Context, name string, timeout time.Duration) error
	// LogsSince calls fn for each log line the container wrote at or after
	// since, oldest first, with the time the runtime recorded for it.
	// Without follow it returns at the end of what exists. With follow it
	// keeps reading until ctx ends, the container goes away, or fn returns
	// an error. A missing container yields no lines and no error.
	LogsSince(ctx context.Context, name string, since time.Time, follow bool, fn func(LogLine) error) error
	// RemoveVolume deletes a named volume and everything in it.
	RemoveVolume(ctx context.Context, name string) error
}
