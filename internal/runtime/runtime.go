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

// ErrUnavailable means the container runtime did not answer. The state of
// every container is then unknown, not "stopped".
var ErrUnavailable = errors.New("the container runtime is not answering")

// Runtime is the container operations Blockyard uses. Every method is safe
// to repeat: running an existing container replaces it, and stopping or
// removing something that is absent succeeds.
type Runtime interface {
	// Ping reports whether the runtime answers.
	Ping(ctx context.Context) error
	// EnsureImage pulls the image when the host does not have it.
	EnsureImage(ctx context.Context, image string) error
	// Run creates the volume when needed, removes any container with the
	// same name, then creates and starts the container.
	Run(ctx context.Context, spec Spec) error
	// Stop stops the container, waiting up to timeout for a clean exit, and
	// removes it. The volume stays.
	Stop(ctx context.Context, name string, timeout time.Duration) error
	// State reports on a container. A missing container is a State with
	// Exists false and no error.
	State(ctx context.Context, name string) (State, error)
	// Logs returns up to tail of the newest log lines, oldest first.
	Logs(ctx context.Context, name string, tail int) ([]string, error)
	// RemoveVolume deletes a named volume and everything in it.
	RemoveVolume(ctx context.Context, name string) error
}
