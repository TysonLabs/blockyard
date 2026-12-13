// Package servers runs Minecraft servers: it turns the desired state stored
// in the database into containers.
//
// The database holds what a person asked for ("this server should run").
// One worker per server reads that state fresh and makes the container
// runtime match it. A request never waits for a container: it records the
// wish, wakes the worker and returns.
package servers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/TysonLabs/blockyard/internal/runtime"
	"github.com/TysonLabs/blockyard/internal/store"
)

// Time limits of the container operations.
const (
	// StopGrace is how long a server gets to save its world and exit. The
	// image waits 60 seconds for Minecraft itself (StopDuration); the
	// container must be given longer than that.
	StopGrace    = 90 * time.Second
	stopDuration = 60 // seconds, passed to the image as STOP_DURATION
	pullTimeout  = 20 * time.Minute
	runTimeout   = 2 * time.Minute
	stopTimeout  = StopGrace + time.Minute
	stateTimeout = 5 * time.Second
	// crashLoopRestarts is how many restarts by the runtime, without the
	// server ever answering, count as a crash loop.
	crashLoopRestarts = 2
)

// Status codes of a server, as pages show them.
const (
	StatusStopped     = "stopped"
	StatusDownloading = "downloading" // pulling the image
	StatusStarting    = "starting"    // container starting, or Minecraft still loading
	StatusRunning     = "running"
	StatusStopping    = "stopping"
	StatusProblem     = "problem" // should run and does not
	StatusUnknown     = "unknown" // the runtime did not answer
)

// Status is what a page shows for a server.
type Status struct {
	Code string
	// Text is a fixed sentence for the person, empty when Code says it all.
	Text string
	// Busy means the state will change by itself soon: pages refresh.
	Busy bool
}

// Fixed sentences for a start that failed. An error's own text goes to the
// log, never to a page.
const (
	msgNoRuntime = "Docker is not answering on the host. A parent must check that Docker is running."
	msgNoImage   = "The Minecraft server image could not be downloaded. A parent can find the reason in the Blockyard log."
	msgNoStart   = "The server could not be started. A parent can find the reason in the Blockyard log."
	msgNoStop    = "The server could not be stopped. A parent can find the reason in the Blockyard log."
	msgNoEULA    = "A parent must accept the Minecraft EULA in Settings first."
)

type worker struct {
	active  bool   // a goroutine is converging this server
	again   bool   // something changed while it worked: go round again
	restart bool   // the next round must replace a running container
	phase   string // Status code while active
	lastErr string // fixed sentence of the last failed round, or ""
}

// Manager owns the workers.
type Manager struct {
	store    *store.Store
	rt       runtime.Runtime
	log      *slog.Logger
	instance string

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.Mutex
	workers map[int64]*worker
	// operations serializes convergence, restore and purge for one server.
	// In particular, a restore must not make a row live while a purge is
	// removing that server's world.
	operations map[int64]*sync.Mutex

	// beforeRemove, when set, runs after a container stopped and before it
	// is removed: the last chance to read its log.
	beforeRemove func(ctx context.Context, serverID int64) error

	// addonDir holds the library's files, named "<sha512>.jar".
	addonDir string
}

// SetBeforeRemove sets the step that runs between stopping a container and
// removing it. Set it before Reconcile. When the step fails the container
// is kept, stopped, and the request is reported as failed.
func (m *Manager) SetBeforeRemove(fn func(ctx context.Context, serverID int64) error) {
	m.beforeRemove = fn
}

// addonFilesDir is the directory inside a container that holds the
// add-on files of the library.
const addonFilesDir = "blockyard-addons"

// msgNoAddon is shown when a library file is not on disk.
const msgNoAddon = "A file of the add-on library is missing on the host. A parent must take the add-on out of the library and approve it again."

// SetAddonDir sets where the library's files are. Set it before Reconcile.
func (m *Manager) SetAddonDir(dir string) { m.addonDir = dir }

// msgNoArchive is shown when the chat log of a stopped server could not be saved.
const msgNoArchive = "The server stopped, but its chat log could not be saved yet. Try again in a moment."

// errArchive marks a failure of the beforeRemove step.
var errArchive = errors.New("the chat log could not be saved")

// stopAndRemove stops a container with its grace period, lets the
// beforeRemove step read its log, and removes it.
func (m *Manager) stopAndRemove(ctx context.Context, id int64) error {
	name := m.ContainerName(id)
	if err := m.rt.Halt(ctx, name, StopGrace); err != nil {
		return err
	}
	if m.beforeRemove != nil {
		if err := m.beforeRemove(ctx, id); err != nil {
			m.log.Error("chat log save before removal failed", "server_id", id, "error", err)
			return errArchive
		}
	}
	return m.rt.Stop(ctx, name, StopGrace)
}

// stopFailure is the fixed sentence for a failed stopAndRemove.
func stopFailure(err error) string {
	switch {
	case errors.Is(err, errArchive):
		return msgNoArchive
	case errors.Is(err, runtime.ErrUnavailable):
		return msgNoRuntime
	}
	return msgNoStop
}

// New builds a manager. Call Reconcile once the process is ready, and Close
// on shutdown.
func New(ctx context.Context, st *store.Store, rt runtime.Runtime, log *slog.Logger) (*Manager, error) {
	instance, err := st.InstanceID(ctx)
	if err != nil {
		return nil, fmt.Errorf("read instance id: %w", err)
	}
	// Workers outlive the request that woke them: the wish is already
	// stored, so the work must finish even if the browser goes away.
	wctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		store: st, rt: rt, log: log, instance: instance, ctx: wctx, cancel: cancel,
		workers: map[int64]*worker{}, operations: map[int64]*sync.Mutex{},
	}, nil
}

// Close stops waking workers and waits for the running ones. Containers
// keep running: they belong to the runtime, not to this process.
func (m *Manager) Close() {
	m.cancel()
	m.wg.Wait()
}

// ContainerName is the name of a server's container.
func (m *Manager) ContainerName(id int64) string {
	return fmt.Sprintf("blockyard-%s-%d", m.instance, id)
}

// VolumeName is the name of the volume that holds a server's world.
func (m *Manager) VolumeName(id int64) string { return m.ContainerName(id) + "-data" }

// Spec builds the container for a server.
func (m *Manager) Spec(sv *store.Server, set store.Settings, addons []*store.Addon, props store.ServerProps, pack *store.ServerPack) runtime.Spec {
	env := []string{
		"EULA=TRUE",
		"TYPE=" + strings.ToUpper(string(sv.Kind)),
		"VERSION=" + sv.Version,
		fmt.Sprintf("MEMORY=%dM", sv.MemoryMB),
		"DIFFICULTY=" + sv.Difficulty,
		"MODE=" + sv.Mode,
		fmt.Sprintf("MAX_PLAYERS=%d", sv.MaxPlayers),
		// Every player proves who they are to Mojang. Offline mode would
		// let anyone join under any name, including an operator's.
		"ONLINE_MODE=TRUE",
		// Only listed players may join, and the lists on this page are the
		// whole truth: a name removed here is removed on the server.
		"ENABLE_WHITELIST=TRUE",
		"ENFORCE_WHITELIST=TRUE",
		"EXISTING_WHITELIST_FILE=SYNCHRONIZE",
		"EXISTING_OPS_FILE=SYNCHRONIZE",
		"WHITELIST=" + strings.Join(sv.AllowList, ","),
		"OPS=" + strings.Join(sv.Operators, ","),
		fmt.Sprintf("STOP_DURATION=%d", stopDuration),
	}
	// Always send a message: the image leaves the old one in the server's
	// own file when the variable is absent, so a cleared field would keep
	// showing the old text.
	motd := sv.MOTD
	if motd == "" {
		motd = defaultMOTD
	}
	env = append(env, "MOTD="+motd)
	// Game settings. The image applies these lines to server.properties
	// in order, after its own variables, and the last line of a key wins.
	// PropertyLines ends with the keys that carry the parent's controls.
	env = append(env, "CUSTOM_SERVER_PROPERTIES="+strings.Join(store.PropertyLines(props, set, store.PackLinkFor(set, pack)), "\n"))
	// Add-ons. The image makes the server's plugin or mod folder match
	// this list exactly, so an empty list removes what was there. The
	// names are built here from stored, validated fields.
	var files []runtime.File
	var paths []string
	for _, a := range addons {
		files = append(files, runtime.File{Name: a.ContainerName(), HostPath: filepath.Join(m.addonDir, a.SHA512+".jar")})
		paths = append(paths, "/"+addonFilesDir+"/"+a.ContainerName())
	}
	switch store.LoaderOf(sv.Kind) {
	case store.LoaderPaper:
		env = append(env, "PLUGINS="+strings.Join(paths, ","))
	case store.LoaderFabric:
		env = append(env, "MODS="+strings.Join(paths, ","))
	default:
		files = nil
	}
	name := m.ContainerName(sv.ID)
	return runtime.Spec{
		FilesDir: addonFilesDir,
		Files:    files,
		Name:     name,
		Image:    set.Image,
		Env:      env,
		Labels: map[string]string{
			"io.github.tysonlabs.blockyard.instance": m.instance,
			"io.github.tysonlabs.blockyard.server":   fmt.Sprint(sv.ID),
		},
		// The limit a parent sets is the Java heap. Java needs memory
		// beyond the heap, so the container gets a quarter more plus 512 MB.
		MemoryBytes: (int64(sv.MemoryMB) + int64(sv.MemoryMB)/4 + 512) << 20,
		Ports:       []runtime.Port{{Host: sv.Port, Container: 25565, Proto: "tcp"}},
		Volume:      m.VolumeName(sv.ID),
		MountPath:   "/data",
		StopTimeout: StopGrace,
	}
}

// wake starts or nudges the worker of a server.
func (m *Manager) wake(id int64, restart bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx.Err() != nil {
		return
	}
	w := m.workers[id]
	if w == nil {
		w = &worker{}
		m.workers[id] = w
	}
	if restart {
		w.restart = true
	}
	if w.active {
		w.again = true
		return
	}
	w.active = true
	w.phase = StatusStarting
	m.wg.Add(1)
	go m.work(id, w)
}

func (m *Manager) work(id int64, w *worker) {
	defer m.wg.Done()
	for {
		m.mu.Lock()
		restart := w.restart
		w.restart, w.again = false, false
		m.mu.Unlock()

		msg := m.converge(id, restart, w)

		m.mu.Lock()
		w.lastErr = msg
		if (!w.again && !w.restart) || m.ctx.Err() != nil {
			w.active = false
			w.phase = ""
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()
	}
}

func (m *Manager) setPhase(w *worker, phase string) {
	m.mu.Lock()
	w.phase = phase
	m.mu.Unlock()
}

func (m *Manager) operation(id int64) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	mu := m.operations[id]
	if mu == nil {
		mu = &sync.Mutex{}
		m.operations[id] = mu
	}
	return mu
}

// converge makes the runtime match the stored wish for one server. It
// returns "" or the fixed sentence of what failed.
func (m *Manager) converge(id int64, restart bool, w *worker) string {
	sv, err := m.store.ServerByID(m.ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return ""
	}
	if err != nil {
		m.log.Error("server read failed", "server_id", id, "error", err)
		return msgNoStart
	}
	name := m.ContainerName(id)
	if sv.Deleted() || sv.Desired != store.DesiredRunning {
		m.setPhase(w, StatusStopping)
		op := m.operation(id)
		op.Lock()
		defer op.Unlock()
		ctx, cancel := context.WithTimeout(m.ctx, stopTimeout)
		defer cancel()
		if err := m.stopAndRemove(ctx, id); err != nil {
			m.log.Error("server stop failed", "server_id", id, "error", err)
			return stopFailure(err)
		}
		return ""
	}

	m.setPhase(w, StatusStarting)
	sctx, cancel := context.WithTimeout(m.ctx, stateTimeout)
	st, err := m.rt.State(sctx, name)
	cancel()
	if err != nil {
		m.log.Error("server state read failed", "server_id", id, "error", err)
		return msgNoRuntime
	}
	if st.Running && !restart {
		return ""
	}
	set, err := m.store.Settings(m.ctx)
	if err != nil {
		m.log.Error("settings read failed", "error", err)
		return msgNoStart
	}
	if !set.EULAAccepted {
		return msgNoEULA
	}
	m.setPhase(w, StatusDownloading)
	pctx, cancel := context.WithTimeout(m.ctx, pullTimeout)
	err = m.rt.EnsureImage(pctx, set.Image)
	cancel()
	if err != nil {
		m.log.Error("image pull failed", "image", set.Image, "error", err)
		if errors.Is(err, runtime.ErrUnavailable) {
			return msgNoRuntime
		}
		return msgNoImage
	}
	// Purge and restore may run while an image downloads, but neither may
	// interleave with the final rechecks and container replacement below.
	op := m.operation(id)
	op.Lock()
	defer op.Unlock()
	// The pull can take minutes. Read the wish again: a stop or a delete
	// that arrived meanwhile must win over this start.
	sv, err = m.store.ServerByID(m.ctx, id)
	if err != nil {
		m.log.Error("server read failed", "server_id", id, "error", err)
		return msgNoStart
	}
	if sv.Deleted() || sv.Desired != store.DesiredRunning {
		m.mu.Lock()
		w.again = true
		m.mu.Unlock()
		return ""
	}
	// Settings can change during a long pull. Re-read them before starting:
	// in particular, EULA acceptance withdrawn meanwhile must prevent the
	// side effect. If the image changed, go around again and pull that image
	// rather than trying to start one that was not ensured.
	latest, err := m.store.Settings(m.ctx)
	if err != nil {
		m.log.Error("settings read failed", "error", err)
		return msgNoStart
	}
	if !latest.EULAAccepted {
		return msgNoEULA
	}
	if latest.Image != set.Image {
		// Keep a restart a restart: the next round would otherwise see a
		// running container and leave it as it is.
		m.mu.Lock()
		w.again = true
		w.restart = w.restart || restart
		m.mu.Unlock()
		return ""
	}
	set = latest
	// Read the add-ons and check their files before anything is stopped: a
	// restart that cannot work must leave the running server as it is.
	addons, err := m.store.ServerAddons(m.ctx, id)
	if err != nil {
		m.log.Error("server add-ons read failed", "server_id", id, "error", err)
		return msgNoStart
	}
	for _, a := range addons {
		if _, err := os.Stat(filepath.Join(m.addonDir, a.SHA512+".jar")); err != nil {
			m.log.Error("add-on file is missing", "server_id", id, "addon_id", a.ID, "error", err)
			return msgNoAddon
		}
	}
	props, err := m.store.ServerProperties(m.ctx, id)
	if err != nil {
		m.log.Error("server game settings read failed", "server_id", id, "error", err)
		return msgNoStart
	}
	pack, err := m.store.ServerPack(m.ctx, id)
	if err != nil {
		m.log.Error("server pack read failed", "server_id", id, "error", err)
		return msgNoStart
	}
	// A container that still runs is stopped the slow way first, so
	// Minecraft saves the world. Run would replace it by force.
	m.setPhase(w, StatusStopping)
	hctx, hcancel := context.WithTimeout(m.ctx, stopTimeout)
	err = m.stopAndRemove(hctx, id)
	hcancel()
	if err != nil {
		m.log.Error("server stop before a start failed", "server_id", id, "error", err)
		return stopFailure(err)
	}
	// A graceful stop can take up to a minute. Read the parent settings one
	// last time so a gate closed while Minecraft was saving takes effect on
	// this replacement container, not the one after it.
	latest, err = m.store.Settings(m.ctx)
	if err != nil {
		m.log.Error("settings read failed", "error", err)
		return msgNoStart
	}
	if !latest.EULAAccepted {
		return msgNoEULA
	}
	if latest.Image != set.Image {
		m.mu.Lock()
		w.again = true
		w.restart = w.restart || restart
		m.mu.Unlock()
		return ""
	}
	set = latest
	m.setPhase(w, StatusStarting)
	rctx, cancel := context.WithTimeout(m.ctx, runTimeout)
	defer cancel()
	if err := m.rt.Run(rctx, m.Spec(sv, set, addons, props, pack)); err != nil {
		m.log.Error("server start failed", "server_id", id, "error", err)
		if errors.Is(err, runtime.ErrUnavailable) {
			return msgNoRuntime
		}
		return msgNoStart
	}
	m.log.Info("server started", "server_id", id, "container", name)
	return ""
}

// Start records that a server should run and wakes its worker. The limits
// are checked in the store, in the same transaction as the change.
func (m *Manager) Start(ctx context.Context, actor store.Actor, id int64) error {
	if _, err := m.store.SetDesired(ctx, actor, id, store.DesiredRunning); err != nil {
		return err
	}
	m.wake(id, false)
	return nil
}

// Stop records that a server should stop and wakes its worker.
func (m *Manager) Stop(ctx context.Context, actor store.Actor, id int64) error {
	if _, err := m.store.SetDesired(ctx, actor, id, store.DesiredStopped); err != nil {
		return err
	}
	m.wake(id, false)
	return nil
}

// Restart replaces the container of a server that should run, which also
// applies changed settings.
func (m *Manager) Restart(ctx context.Context, actor store.Actor, id int64) error {
	if _, err := m.store.AuditRestart(ctx, actor, id); err != nil {
		return err
	}
	m.wake(id, true)
	return nil
}

// Delete marks a server deleted and stops it. The world stays.
func (m *Manager) Delete(ctx context.Context, actor store.Actor, id int64) error {
	if _, err := m.store.DeleteServer(ctx, actor, id); err != nil {
		return err
	}
	m.wake(id, false)
	return nil
}

// Restore brings a deleted server back while excluding a concurrent purge
// or worker operation for the same server.
func (m *Manager) Restore(ctx context.Context, actor store.Actor, id int64) error {
	op := m.operation(id)
	op.Lock()
	defer op.Unlock()
	_, err := m.store.RestoreServer(ctx, actor, id)
	return err
}

// Purge removes a deleted server's world for good. The volume goes first
// and the record second: if the record fails, a repeat finds no volume and
// completes; the opposite order could report a world gone that still exists.
func (m *Manager) Purge(ctx context.Context, actor store.Actor, id int64) error {
	op := m.operation(id)
	op.Lock()
	defer op.Unlock()

	sv, err := m.store.ServerByID(ctx, id)
	if err != nil {
		return err
	}
	if !sv.Deleted() {
		return store.ErrNotDeleted
	}
	if sv.PurgedAt != 0 {
		return store.ErrPurged
	}
	// From here the work must finish even if the browser goes away.
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	if err := m.stopAndRemove(pctx, id); err != nil {
		return err
	}
	if err := m.rt.RemoveVolume(pctx, m.VolumeName(id)); err != nil {
		return err
	}
	return m.store.MarkPurged(pctx, actor, id)
}

// Reconcile wakes the worker of every server, so containers match the
// database after a restart of Blockyard or of the host.
func (m *Manager) Reconcile(ctx context.Context) error {
	for _, deleted := range []bool{false, true} {
		list, err := m.store.ListServers(ctx, deleted)
		if err != nil {
			return err
		}
		for _, sv := range list {
			if sv.PurgedAt == 0 {
				m.wake(sv.ID, false)
			}
		}
	}
	return nil
}

// Idle reports whether no worker is active. Tests wait on it.
func (m *Manager) Idle() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, w := range m.workers {
		if w.active {
			return false
		}
	}
	return true
}

// RuntimeUp reports whether the container runtime answers.
func (m *Manager) RuntimeUp(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, stateTimeout)
	defer cancel()
	return m.rt.Ping(ctx) == nil
}

// Status reports what a page should show for a server.
func (m *Manager) Status(ctx context.Context, sv *store.Server) Status {
	m.mu.Lock()
	var phase, lastErr string
	if w := m.workers[sv.ID]; w != nil {
		if w.active {
			phase = w.phase
		}
		lastErr = w.lastErr
	}
	m.mu.Unlock()
	switch phase {
	case StatusDownloading:
		return Status{Code: phase, Busy: true, Text: "Downloading the Minecraft server image. The first time takes a few minutes."}
	case StatusStarting, StatusStopping:
		return Status{Code: phase, Busy: true}
	}
	if sv.Deleted() {
		return Status{Code: StatusStopped}
	}
	ctx, cancel := context.WithTimeout(ctx, stateTimeout)
	defer cancel()
	st, err := m.rt.State(ctx, m.ContainerName(sv.ID))
	if err != nil {
		return Status{Code: StatusUnknown, Text: msgNoRuntime}
	}
	if sv.Desired != store.DesiredRunning {
		if lastErr != "" {
			return Status{Code: StatusProblem, Text: lastErr}
		}
		if st.Running {
			return Status{Code: StatusStopping, Busy: true}
		}
		return Status{Code: StatusStopped}
	}
	switch {
	case st.Restarting || (st.Running && st.Health != "healthy" && st.Restarts >= crashLoopRestarts):
		// The runtime starts a server again when it exits by itself. A
		// server that fails at once does that for ever: say so.
		return Status{Code: StatusProblem, Text: "The server keeps stopping and starting again. Look at the log below for the reason, then change the server or stop it."}
	case st.Running && st.Health == "starting":
		return Status{Code: StatusStarting, Busy: true, Text: "Minecraft is loading. A new world takes a minute or two."}
	case st.Running && st.Health == "unhealthy":
		return Status{Code: StatusProblem, Text: "The server runs but does not answer. Look at the log below, or restart it."}
	case st.Running && lastErr != "":
		// A restart that failed before it replaced the container leaves
		// the old one running, without the changes. Do not hide that.
		return Status{Code: StatusRunning, Text: "The last restart did not work, so the server still runs as it was. " + lastErr}
	case st.Running:
		return Status{Code: StatusRunning}
	case lastErr != "":
		return Status{Code: StatusProblem, Text: lastErr}
	case st.Exists:
		return Status{Code: StatusProblem, Text: fmt.Sprintf("The server stopped by itself (exit code %d). Look at the log below, then restart it.", st.ExitCode)}
	}
	return Status{Code: StatusProblem, Text: "The server is not running. Restart it."}
}

// Logs returns the newest lines of a server's output. The lines come from
// the Minecraft server and from players: treat them as text, never as markup.
func (m *Manager) Logs(ctx context.Context, id int64, tail int) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, stateTimeout)
	defer cancel()
	lines, err := m.rt.Logs(ctx, m.ContainerName(id), tail)
	if err != nil {
		return nil, err
	}
	for i, l := range lines {
		lines[i] = CleanLogLine(l)
	}
	return lines, nil
}

// ansiRE matches a terminal escape sequence: colour codes and the like.
var ansiRE = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b[@-Z\\\\-_]")

// defaultMOTD is Minecraft's own message for the server list.
const defaultMOTD = "A Minecraft Server"

// maxLogLine caps one shown log line, in bytes.
const maxLogLine = 2000

// CleanLogLine makes a log line plain text for a page: terminal escape
// sequences are removed, any other control character becomes a space, and
// a very long line is cut.
func CleanLogLine(line string) string {
	line = ansiRE.ReplaceAllString(line, "")
	line = strings.Map(func(r rune) rune {
		if r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == utf8.RuneError {
			return ' '
		}
		return r
	}, line)
	if len(line) > maxLogLine {
		cut := maxLogLine
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		line = line[:cut] + " …"
	}
	return line
}
