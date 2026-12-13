package servers

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/TysonLabs/blockyard/internal/runtime"
	"github.com/TysonLabs/blockyard/internal/store"
)

type fixture struct {
	t   *testing.T
	st  *store.Store
	rt  *runtime.Fake
	mgr *Manager
	kid store.Actor
}

type heldPullRuntime struct {
	*runtime.Fake
	started chan struct{}
	release chan struct{}
}

func (r *heldPullRuntime) EnsureImage(ctx context.Context, image string) error {
	close(r.started)
	select {
	case <-r.release:
		return r.Fake.EnsureImage(ctx, image)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	set := store.DefaultSettings()
	set.EULAAccepted, set.MaxRunning = true, 5
	if _, err := st.SaveSettings(ctx, store.Actor{Name: "parent"}, set); err != nil {
		t.Fatal(err)
	}
	rt := runtime.NewFake()
	mgr, err := New(ctx, st, rt, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	return &fixture{t: t, st: st, rt: rt, mgr: mgr, kid: store.Actor{Name: "kiddo"}}
}

func (f *fixture) create(name string, change func(*store.ServerInput)) *store.Server {
	f.t.Helper()
	in := store.ServerInput{Name: name, Kind: store.KindPaper, Version: "LATEST", MemoryMB: 2048, Difficulty: "normal", Mode: "survival", MaxPlayers: 10}
	if change != nil {
		change(&in)
	}
	sv, err := f.st.CreateServer(context.Background(), f.kid, in)
	if err != nil {
		f.t.Fatal(err)
	}
	return sv
}

// settle waits until no worker is active.
func (f *fixture) settle() {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !f.mgr.Idle() {
		if time.Now().After(deadline) {
			f.t.Fatal("workers did not settle")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (f *fixture) status(id int64) Status {
	f.t.Helper()
	sv, err := f.st.ServerByID(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.mgr.Status(context.Background(), sv)
}

func envOf(spec runtime.Spec) map[string]string {
	m := map[string]string{}
	for _, kv := range spec.Env {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

func TestStartStop_ContainerMatchesTheServer(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sv := f.create("Survival", func(in *store.ServerInput) {
		in.AllowList, in.Operators, in.MOTD = []string{"Steve", "Alex"}, []string{"Steve"}, "Hello there"
	})
	if got := f.status(sv.ID); got.Code != StatusStopped || got.Busy {
		t.Fatalf("new server status = %+v", got)
	}

	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	name := f.mgr.ContainerName(sv.ID)
	spec, running, ok := f.rt.Container(name)
	if !ok || !running {
		t.Fatalf("container %s: exists %v, running %v", name, ok, running)
	}
	env := envOf(spec)
	for k, want := range map[string]string{
		"EULA": "TRUE", "TYPE": "PAPER", "VERSION": "LATEST", "MEMORY": "2048M", "ONLINE_MODE": "TRUE",
		"ENABLE_WHITELIST": "TRUE", "ENFORCE_WHITELIST": "TRUE", "EXISTING_WHITELIST_FILE": "SYNCHRONIZE",
		"EXISTING_OPS_FILE": "SYNCHRONIZE", "WHITELIST": "Steve,Alex", "OPS": "Steve", "MOTD": "Hello there",
		"DIFFICULTY": "normal", "MODE": "survival", "MAX_PLAYERS": "10", "STOP_DURATION": "60",
	} {
		if env[k] != want {
			t.Errorf("env %s = %q, want %q", k, env[k], want)
		}
	}
	if spec.Image != store.DefaultSettings().Image || spec.Volume != f.mgr.VolumeName(sv.ID) || spec.MountPath != "/data" {
		t.Errorf("spec image/volume = %q %q %q", spec.Image, spec.Volume, spec.MountPath)
	}
	if len(spec.Ports) != 1 || spec.Ports[0] != (runtime.Port{Host: sv.Port, Container: 25565, Proto: "tcp"}) {
		t.Errorf("ports = %+v", spec.Ports)
	}
	// 2048 MB of heap needs room beyond the heap, and the container must
	// be given longer to stop than Minecraft takes to save.
	if spec.MemoryBytes != (2048+512+512)<<20 {
		t.Errorf("memory limit = %d MB", spec.MemoryBytes>>20)
	}
	if spec.StopTimeout <= stopDuration*time.Second {
		t.Errorf("stop timeout %v is not longer than the image's %ds", spec.StopTimeout, stopDuration)
	}
	if !strings.HasPrefix(name, "blockyard-") || !strings.HasSuffix(spec.Volume, "-data") {
		t.Errorf("names = %q %q", name, spec.Volume)
	}

	// Minecraft is still loading until the health check passes.
	if got := f.status(sv.ID); got.Code != StatusStarting || !got.Busy {
		t.Fatalf("status while loading = %+v", got)
	}
	f.rt.SetHealth(name, "healthy")
	if got := f.status(sv.ID); got.Code != StatusRunning || got.Busy {
		t.Fatalf("status when ready = %+v", got)
	}
	f.rt.SetHealth(name, "unhealthy")
	if got := f.status(sv.ID); got.Code != StatusProblem {
		t.Fatalf("status when unhealthy = %+v", got)
	}

	if err := f.mgr.Stop(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if _, _, ok := f.rt.Container(name); ok {
		t.Fatal("container still exists after stop")
	}
	if !f.rt.HasVolume(f.mgr.VolumeName(sv.ID)) {
		t.Fatal("stop removed the world")
	}
	if got := f.status(sv.ID); got.Code != StatusStopped {
		t.Fatalf("status after stop = %+v", got)
	}
}

// A stop that arrives while a start is still in the runtime must win.
func TestStopDuringStart_Wins(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sv := f.create("Survival", nil)
	hold := make(chan struct{})
	f.rt.Set(func(r *runtime.Fake) { r.Hold = hold })

	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.status(sv.ID); !got.Busy {
		t.Fatalf("status during start = %+v", got)
	}
	if err := f.mgr.Stop(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.rt.Set(func(r *runtime.Fake) { r.Hold = nil })
	close(hold)
	f.settle()
	if _, running, _ := f.rt.Container(f.mgr.ContainerName(sv.ID)); running {
		t.Fatal("the server runs although the last request was a stop")
	}
	if got := f.status(sv.ID); got.Code != StatusStopped {
		t.Fatalf("final status = %+v", got)
	}
}

func TestRestart_ReplacesTheContainerWithNewSettings(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sv := f.create("Survival", nil)
	if err := f.mgr.Restart(ctx, f.kid, sv.ID); !errors.Is(err, store.ErrNotRunning) {
		t.Fatalf("restart of a stopped server: %v", err)
	}
	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	in := store.ServerInput{Name: "Survival", Kind: store.KindPaper, Version: "1.21.4", MemoryMB: 3072, Difficulty: "hard", Mode: "survival", MaxPlayers: 5}
	if _, err := f.st.UpdateServer(ctx, f.kid, sv.ID, in); err != nil {
		t.Fatal(err)
	}
	// A second start is not a restart: the running container stays as it is.
	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	spec, _, _ := f.rt.Container(f.mgr.ContainerName(sv.ID))
	if envOf(spec)["VERSION"] != "LATEST" {
		t.Fatal("a start replaced a running container")
	}
	if err := f.mgr.Restart(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	spec, running, _ := f.rt.Container(f.mgr.ContainerName(sv.ID))
	if env := envOf(spec); !running || env["VERSION"] != "1.21.4" || env["MEMORY"] != "3072M" || env["DIFFICULTY"] != "hard" {
		t.Fatalf("after restart: running %v env %v", running, env)
	}
}

func TestFailures_AreFixedSentencesAndUnknownIsNotStopped(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sv := f.create("Survival", nil)

	// Docker does not answer: the state is unknown, never "stopped".
	f.rt.Set(func(r *runtime.Fake) { r.Down = true })
	if got := f.status(sv.ID); got.Code != StatusUnknown || got.Text == "" {
		t.Fatalf("status with the runtime down = %+v", got)
	}
	if f.mgr.RuntimeUp(ctx) {
		t.Fatal("RuntimeUp with the runtime down")
	}
	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	f.rt.Set(func(r *runtime.Fake) { r.Down = false })
	if got := f.status(sv.ID); got.Code != StatusProblem || got.Text != msgNoRuntime {
		t.Fatalf("status after a start with the runtime down = %+v", got)
	}

	// The image cannot be pulled. The page gets a fixed sentence, not the
	// error's own text.
	f.rt.Set(func(r *runtime.Fake) { r.PullErr = errors.New("secret registry detail") })
	if err := f.mgr.Restart(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if got := f.status(sv.ID); got.Code != StatusProblem || got.Text != msgNoImage || strings.Contains(got.Text, "secret") {
		t.Fatalf("status after a failed pull = %+v", got)
	}

	// The container cannot start.
	f.rt.Set(func(r *runtime.Fake) { r.PullErr, r.RunErr = nil, errors.New("port is already allocated") })
	if err := f.mgr.Restart(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if got := f.status(sv.ID); got.Code != StatusProblem || got.Text != msgNoStart {
		t.Fatalf("status after a failed run = %+v", got)
	}

	// It works on the next try, and the old failure is gone.
	f.rt.Set(func(r *runtime.Fake) { r.RunErr = nil })
	if err := f.mgr.Restart(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if got := f.status(sv.ID); got.Code != StatusStarting {
		t.Fatalf("status after recovery = %+v", got)
	}

	// A server that the runtime restarts again and again is a problem,
	// even while each new try reports "starting". One that answers is not.
	f.rt.SetRestarts(f.mgr.ContainerName(sv.ID), 3)
	if got := f.status(sv.ID); got.Code != StatusProblem || !strings.Contains(got.Text, "keeps stopping") || got.Busy {
		t.Fatalf("status in a crash loop = %+v", got)
	}
	f.rt.SetHealth(f.mgr.ContainerName(sv.ID), "healthy")
	if got := f.status(sv.ID); got.Code != StatusRunning {
		t.Fatalf("status of a healthy server that was restarted before = %+v", got)
	}

	// A server that exits by itself is a problem with its exit code.
	f.rt.Crash(f.mgr.ContainerName(sv.ID), 137)
	if got := f.status(sv.ID); got.Code != StatusProblem || !strings.Contains(got.Text, "137") {
		t.Fatalf("status after a crash = %+v", got)
	}
}

func TestStart_RefusedWithoutEULAEvenIfAsked(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sv := f.create("Survival", nil)
	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	// The parent withdraws the acceptance; a restart must not run a server.
	set, _ := f.st.Settings(ctx)
	set.EULAAccepted = false
	if _, err := f.st.SaveSettings(ctx, store.Actor{Name: "parent"}, set); err != nil {
		t.Fatal(err)
	}
	before := len(f.rt.Calls)
	if err := f.mgr.Restart(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	for _, c := range f.rt.Calls[before:] {
		if strings.HasPrefix(c, "run ") {
			t.Fatal("a container was started without the EULA")
		}
	}
	if got := f.status(sv.ID); got.Code == StatusProblem && got.Text != msgNoEULA {
		t.Fatalf("status = %+v", got)
	}
}

func TestStart_EULAWithdrawalDuringPullPreventsRun(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sv := f.create("Survival", nil)
	rt := &heldPullRuntime{Fake: f.rt, started: make(chan struct{}), release: make(chan struct{})}
	f.mgr.rt = rt

	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-rt.started:
	case <-time.After(5 * time.Second):
		t.Fatal("image pull did not start")
	}
	set, err := f.st.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	set.EULAAccepted = false
	if _, err := f.st.SaveSettings(ctx, store.Actor{Name: "parent"}, set); err != nil {
		t.Fatal(err)
	}
	close(rt.release)
	f.settle()

	if _, running, _ := f.rt.Container(f.mgr.ContainerName(sv.ID)); running {
		t.Fatal("server started after EULA acceptance was withdrawn during the pull")
	}
	if got := f.status(sv.ID); got.Code != StatusProblem || got.Text != msgNoEULA {
		t.Fatalf("status after EULA withdrawal = %+v", got)
	}
}

// A restart that cannot pull the image leaves the old container running.
// The page must say that the restart did not work.
func TestRestartThatFails_IsShownWhileTheOldServerRuns(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sv := f.create("Survival", nil)
	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	name := f.mgr.ContainerName(sv.ID)
	f.rt.SetHealth(name, "healthy")

	// The parent names an image that cannot be pulled; the kid restarts.
	set, _ := f.st.Settings(ctx)
	set.Image = "example/does-not-exist:1"
	if _, err := f.st.SaveSettings(ctx, store.Actor{Name: "parent"}, set); err != nil {
		t.Fatal(err)
	}
	f.rt.Set(func(r *runtime.Fake) { r.PullErr = errors.New("manifest unknown") })
	if err := f.mgr.Restart(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if _, running, _ := f.rt.Container(name); !running {
		t.Fatal("a failed restart stopped the old server")
	}
	got := f.status(sv.ID)
	if got.Code != StatusRunning || !strings.Contains(got.Text, "did not work") || !strings.Contains(got.Text, msgNoImage) {
		t.Fatalf("status after a failed restart = %+v", got)
	}

	// The next good restart clears it and uses the new image.
	f.rt.Set(func(r *runtime.Fake) { r.PullErr = nil })
	if err := f.mgr.Restart(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	f.rt.SetHealth(name, "healthy")
	spec, _, _ := f.rt.Container(name)
	if got := f.status(sv.ID); got.Code != StatusRunning || got.Text != "" || spec.Image != "example/does-not-exist:1" {
		t.Fatalf("after a good restart: status %+v image %q", got, spec.Image)
	}
}

// firstPullHeld holds only the first image pull, so a test can change
// something while it is in flight.
type firstPullHeld struct {
	*runtime.Fake
	once    sync.Once
	started chan struct{}
	release chan struct{}
}

func (r *firstPullHeld) EnsureImage(ctx context.Context, image string) error {
	first := false
	r.once.Do(func() { first = true })
	if first {
		close(r.started)
		select {
		case <-r.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return r.Fake.EnsureImage(ctx, image)
}

// A restart stops Minecraft with its grace period before the container is
// replaced. A forced replace would lose what was not saved yet.
func TestRestart_StopsGracefullyBeforeReplacing(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sv := f.create("Survival", nil)
	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	name := f.mgr.ContainerName(sv.ID)
	f.rt.Set(func(r *runtime.Fake) { r.Calls = nil })
	if err := f.mgr.Restart(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	var calls []string
	f.rt.Set(func(r *runtime.Fake) { calls = append(calls, r.Calls...) })
	stop, run := -1, -1
	for i, c := range calls {
		if c == "stop "+name && stop < 0 {
			stop = i
		}
		if c == "run "+name {
			run = i
		}
	}
	if stop < 0 || run < 0 || stop > run {
		t.Fatalf("restart calls = %v, want a stop before the run", calls)
	}
}

// The image changes while a restart pulls the old one. The restart must
// still replace the container, with the new image.
func TestRestart_ImageChangedDuringPullStillReplaces(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sv := f.create("Survival", nil)
	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	name := f.mgr.ContainerName(sv.ID)
	rt := &firstPullHeld{Fake: f.rt, started: make(chan struct{}), release: make(chan struct{})}
	f.mgr.rt = rt

	if err := f.mgr.Restart(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-rt.started:
	case <-time.After(5 * time.Second):
		t.Fatal("image pull did not start")
	}
	set, _ := f.st.Settings(ctx)
	set.Image = "example/other:2"
	if _, err := f.st.SaveSettings(ctx, store.Actor{Name: "parent"}, set); err != nil {
		t.Fatal(err)
	}
	close(rt.release)
	f.settle()

	spec, running, _ := f.rt.Container(name)
	if !running || spec.Image != "example/other:2" {
		t.Fatalf("after the restart: running %v, image %q", running, spec.Image)
	}
}

func TestCleanLogLine(t *testing.T) {
	for _, c := range [][2]string{
		{"\x1b[1;31m[mc-image-helper] ERROR\x1b[0;39m done", "[mc-image-helper] ERROR done"},
		{"tab\there \x07bell", "tab here  bell"},
		{"<Steve> §chello <b>", "<Steve> §chello <b>"},
		{"caf\xc3\xa9 \xff end", "café   end"},
	} {
		if got := CleanLogLine(c[0]); got != c[1] {
			t.Errorf("CleanLogLine(%q) = %q, want %q", c[0], got, c[1])
		}
	}
	long := CleanLogLine(strings.Repeat("é", 3000))
	if len(long) > maxLogLine+8 || !strings.HasSuffix(long, " …") || !utf8.ValidString(long) {
		t.Errorf("long line: %d bytes, valid %v", len(long), utf8.ValidString(long))
	}
}

func TestDeleteAndPurge(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	parent := store.Actor{Name: "parent"}
	sv := f.create("Survival", nil)
	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if err := f.mgr.Purge(ctx, parent, sv.ID); !errors.Is(err, store.ErrNotDeleted) {
		t.Fatalf("purge of a live server: %v", err)
	}
	if !f.rt.HasVolume(f.mgr.VolumeName(sv.ID)) {
		t.Fatal("a refused purge removed the world")
	}

	if err := f.mgr.Delete(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if _, _, ok := f.rt.Container(f.mgr.ContainerName(sv.ID)); ok {
		t.Fatal("a deleted server still has a container")
	}
	if !f.rt.HasVolume(f.mgr.VolumeName(sv.ID)) {
		t.Fatal("delete removed the world: only a purge may")
	}

	// When the runtime fails, the purge is not recorded.
	f.rt.Set(func(r *runtime.Fake) { r.Down = true })
	if err := f.mgr.Purge(ctx, parent, sv.ID); err == nil {
		t.Fatal("purge succeeded with the runtime down")
	}
	f.rt.Set(func(r *runtime.Fake) { r.Down = false })
	if got, _ := f.st.ServerByID(ctx, sv.ID); got.PurgedAt != 0 {
		t.Fatal("a failed purge was recorded as done")
	}

	if err := f.mgr.Purge(ctx, parent, sv.ID); err != nil {
		t.Fatal(err)
	}
	if f.rt.HasVolume(f.mgr.VolumeName(sv.ID)) {
		t.Fatal("purge left the world")
	}
	if got, _ := f.st.ServerByID(ctx, sv.ID); got.PurgedAt == 0 {
		t.Fatal("purge was not recorded")
	}
	if err := f.mgr.Purge(ctx, parent, sv.ID); !errors.Is(err, store.ErrPurged) {
		t.Fatalf("second purge: %v", err)
	}
}

func TestPurgeAndRestoreAreSerialized(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	parent := store.Actor{Name: "parent"}
	sv := f.create("Survival", nil)
	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if err := f.mgr.Delete(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()

	hold := make(chan struct{})
	before := 0
	f.rt.Set(func(r *runtime.Fake) {
		r.Hold = hold
		before = len(r.Calls)
	})
	purgeDone := make(chan error, 1)
	go func() { purgeDone <- f.mgr.Purge(ctx, parent, sv.ID) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		seen := false
		f.rt.Set(func(r *runtime.Fake) {
			for _, call := range r.Calls[before:] {
				seen = seen || call == "halt "+f.mgr.ContainerName(sv.ID)
			}
		})
		if seen {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("purge did not reach the runtime")
		}
		time.Sleep(2 * time.Millisecond)
	}
	restoreDone := make(chan error, 1)
	go func() { restoreDone <- f.mgr.Restore(ctx, parent, sv.ID) }()
	select {
	case err := <-restoreDone:
		t.Fatalf("restore completed while purge was removing the world: %v", err)
	case <-time.After(20 * time.Millisecond):
	}

	f.rt.Set(func(r *runtime.Fake) { r.Hold = nil })
	close(hold)
	if err := <-purgeDone; err != nil {
		t.Fatal(err)
	}
	if err := <-restoreDone; !errors.Is(err, store.ErrPurged) {
		t.Fatalf("restore after purge = %v, want ErrPurged", err)
	}
	if f.rt.HasVolume(f.mgr.VolumeName(sv.ID)) {
		t.Fatal("purge left the world volume")
	}
	if got, err := f.st.ServerByID(ctx, sv.ID); err != nil || !got.Deleted() || got.PurgedAt == 0 {
		t.Fatalf("server after purge/restore race = %+v, %v", got, err)
	}
}

// After a restart of Blockyard the containers must match the database.
func TestReconcile(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	should := f.create("Should run", nil)
	shouldNot := f.create("Should not run", nil)
	deleted := f.create("Deleted", nil)
	for _, sv := range []*store.Server{should, shouldNot, deleted} {
		if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
			t.Fatal(err)
		}
	}
	f.settle()
	// Blockyard was down while these changes were recorded, so no worker
	// acted on them; and the first server's container went away.
	if _, err := f.st.SetDesired(ctx, f.kid, shouldNot.ID, store.DesiredStopped); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.DeleteServer(ctx, f.kid, deleted.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.rt.Stop(ctx, f.mgr.ContainerName(should.ID), 0); err != nil {
		t.Fatal(err)
	}

	if err := f.mgr.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if _, running, _ := f.rt.Container(f.mgr.ContainerName(should.ID)); !running {
		t.Error("a server that should run was not started")
	}
	for _, sv := range []*store.Server{shouldNot, deleted} {
		if _, _, ok := f.rt.Container(f.mgr.ContainerName(sv.ID)); ok {
			t.Errorf("%s still has a container", sv.Name)
		}
	}
	if f.rt.RunningCount() != 1 {
		t.Errorf("%d containers run, want 1", f.rt.RunningCount())
	}
}

// The step between stop and removal runs on every path that removes a
// container: stop, restart and purge. When it fails the container stays.
func TestBeforeRemove_RunsOnEveryRemovalAndBlocksItOnFailure(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	var mu sync.Mutex
	var fail error
	calls := 0
	f.mgr.SetBeforeRemove(func(_ context.Context, id int64) error {
		mu.Lock()
		defer mu.Unlock()
		// The container must still be there, stopped, with its log.
		if _, running, ok := f.rt.Container(f.mgr.ContainerName(id)); ok {
			if running {
				t.Error("the step ran while the container was still running")
			}
			calls++
		}
		return fail
	})
	count := func() int { mu.Lock(); defer mu.Unlock(); return calls }
	sv := f.create("Survival", nil)
	name := f.mgr.ContainerName(sv.ID)
	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()

	if err := f.mgr.Restart(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if count() != 1 {
		t.Fatalf("after a restart the step ran %d times, want 1", count())
	}

	// A failing step keeps the stopped container and says so.
	mu.Lock()
	fail = errors.New("database is busy")
	mu.Unlock()
	if err := f.mgr.Stop(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if _, running, ok := f.rt.Container(name); !ok || running {
		t.Fatalf("after a failed step: container exists %v, running %v; want kept and stopped", ok, running)
	}
	if got := f.status(sv.ID); got.Code != StatusProblem || got.Text != msgNoArchive {
		t.Fatalf("status after a failed step = %+v", got)
	}

	// The next stop request finishes the job.
	mu.Lock()
	fail = nil
	mu.Unlock()
	if err := f.mgr.Stop(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if _, _, ok := f.rt.Container(name); ok {
		t.Fatal("the container is still there after the step worked")
	}
	if count() != 3 {
		t.Fatalf("the step ran %d times, want 3", count())
	}
}

// A server's add-ons reach the container as files plus an exact list. A
// server without add-ons gets an empty list, which makes the image remove
// what was there.
func TestSpec_AddonsBecomeFilesAndAnExactList(t *testing.T) {
	f := newFixture(t)
	f.mgr.SetAddonDir("/var/lib/blockyard/addons")
	set, _ := f.st.Settings(context.Background())
	a := &store.Addon{ID: 7, AddonFile: store.AddonFile{Filename: "LuckPerms.jar", SHA512: strings.Repeat("ab", 64), Loader: store.LoaderPaper}}
	b := &store.Addon{ID: 9, AddonFile: store.AddonFile{Filename: "LuckPerms.jar", SHA512: strings.Repeat("cd", 64), Loader: store.LoaderPaper}}

	paper := f.create("Paper", nil)
	spec := f.mgr.Spec(paper, set, []*store.Addon{a, b}, store.ServerProps{}, nil)
	if got := envOf(spec)["PLUGINS"]; got != "/blockyard-addons/by7-LuckPerms.jar,/blockyard-addons/by9-LuckPerms.jar" {
		t.Errorf("PLUGINS = %q", got)
	}
	if len(spec.Files) != 2 || spec.FilesDir != "blockyard-addons" || spec.Files[0].Name != "by7-LuckPerms.jar" ||
		spec.Files[0].HostPath != "/var/lib/blockyard/addons/"+strings.Repeat("ab", 64)+".jar" {
		t.Errorf("files = %+v in %q", spec.Files, spec.FilesDir)
	}
	if _, has := envOf(spec)["MODS"]; has {
		t.Error("a Paper server got a MODS list")
	}
	if v, has := envOf(f.mgr.Spec(paper, set, nil, store.ServerProps{}, nil))["PLUGINS"]; !has || v != "" {
		t.Errorf("no add-ons: PLUGINS present %v, value %q; want present and empty", has, v)
	}

	_, err := f.st.SaveSettings(context.Background(), store.Actor{Name: "parent"}, func() store.Settings { set.AllowPartialChat = true; return set }())
	if err != nil {
		t.Fatal(err)
	}
	fabric := f.create("Fabric", func(in *store.ServerInput) { in.Kind = store.KindFabric })
	if v, has := envOf(f.mgr.Spec(fabric, set, nil, store.ServerProps{}, nil))["MODS"]; !has || v != "" {
		t.Errorf("Fabric: MODS present %v, value %q", has, v)
	}
	vanilla := f.create("Vanilla", func(in *store.ServerInput) { in.Kind = store.KindVanilla })
	vs := f.mgr.Spec(vanilla, set, []*store.Addon{a}, store.ServerProps{}, nil)
	if _, p := envOf(vs)["PLUGINS"]; p || len(vs.Files) != 0 {
		t.Errorf("a Vanilla server got add-ons: %+v", vs.Files)
	}
}

// A library file that is gone from the disk stops the start with a clear
// sentence; the server does not start without an add-on it should have.
func TestStart_MissingAddonFileIsAProblem(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	dir := t.TempDir()
	f.mgr.SetAddonDir(dir)
	sv := f.create("Survival", nil)
	req, err := f.st.RequestAddon(ctx, f.kid, store.NewAddonRequest{AddonFile: store.AddonFile{ProjectID: "Vebnzrzj", VersionID: "ver00001",
		Title: "LuckPerms", Loader: store.LoaderPaper, Filename: "LuckPerms.jar", SHA512: strings.Repeat("ab", 64), Size: 5},
		URL: "https://cdn.modrinth.com/x.jar", Reason: "ranks"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.st.ApproveAddonRequest(ctx, store.Actor{Name: "parent"}, req.ID, req.SHA512, req.Size)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.AddServerAddon(ctx, f.kid, sv.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if got := f.status(sv.ID); got.Code != StatusProblem || got.Text != msgNoAddon {
		t.Fatalf("status with a missing file = %+v", got)
	}
	if _, _, ok := f.rt.Container(f.mgr.ContainerName(sv.ID)); ok {
		t.Fatal("a container was made without the add-on file")
	}
	// With the file there, the start works and the container gets it.
	if err := os.WriteFile(filepath.Join(dir, a.SHA512+".jar"), []byte("PK..."), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	spec, running, ok := f.rt.Container(f.mgr.ContainerName(sv.ID))
	if !ok || !running || len(spec.Files) != 1 || spec.Files[0].Name != a.ContainerName() {
		t.Fatalf("container: ok %v running %v files %+v", ok, running, spec.Files)
	}
}

// A restart that cannot work, because a library file is gone, leaves the
// running server as it is.
func TestRestart_MissingAddonFileKeepsTheRunningServer(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	dir := t.TempDir()
	f.mgr.SetAddonDir(dir)
	sv := f.create("Survival", nil)
	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	req, err := f.st.RequestAddon(ctx, f.kid, store.NewAddonRequest{AddonFile: store.AddonFile{ProjectID: "Vebnzrzj", VersionID: "ver00001",
		Title: "LuckPerms", Loader: store.LoaderPaper, Filename: "LuckPerms.jar", SHA512: strings.Repeat("ab", 64), Size: 5},
		URL: "https://cdn.modrinth.com/x.jar", Reason: "ranks"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.st.ApproveAddonRequest(ctx, store.Actor{Name: "parent"}, req.ID, req.SHA512, req.Size)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.AddServerAddon(ctx, f.kid, sv.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.mgr.Restart(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if _, running, ok := f.rt.Container(f.mgr.ContainerName(sv.ID)); !ok || !running {
		t.Fatalf("the running server was removed for a restart that could not work: exists %v, running %v", ok, running)
	}
}

// A start carries the server's game settings as one variable, and the
// keys that hold the parent's controls are its last lines.
func TestStart_SendsGameSettingsWithTheLockedKeysLast(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sv := f.create("Survival", nil)
	if err := f.st.SaveServerProperties(ctx, f.kid, sv.ID, map[string]string{"pvp": "false"}, map[string]string{"zz-key": "1"}); err != nil {
		t.Fatal(err)
	}
	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	spec, running, ok := f.rt.Container(f.mgr.ContainerName(sv.ID))
	if !ok || !running {
		t.Fatalf("container: exists %v, running %v", ok, running)
	}
	v, has := envOf(spec)["CUSTOM_SERVER_PROPERTIES"]
	if !has {
		t.Fatal("no CUSTOM_SERVER_PROPERTIES")
	}
	lines := strings.Split(v, "\n")
	last := map[string]int{}
	for i, l := range lines {
		last[strings.SplitN(l, "=", 2)[0]] = i
	}
	if lines[last["pvp"]] != "pvp=false" || lines[last["zz-key"]] != "zz-key=1" {
		t.Fatalf("lines = %v", lines)
	}
	if lines[last["online-mode"]] != "online-mode=true" || lines[last["white-list"]] != "white-list=true" ||
		last["online-mode"] < last["pvp"] || last["online-mode"] < last["zz-key"] {
		t.Fatalf("the locked keys are not the last word: %v", lines)
	}
}

// A parent can close a game-settings gate while a restart is waiting for
// Minecraft to save. The replacement must use the closed gate.
func TestRestart_GateClosedDuringStopTakesEffect(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	set, err := f.st.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	set.AllowCommandBlocks = true
	if _, err := f.st.SaveSettings(ctx, store.Actor{Name: "parent"}, set); err != nil {
		t.Fatal(err)
	}
	sv := f.create("Survival", nil)
	if err := f.st.SaveServerProperties(ctx, f.kid, sv.ID, map[string]string{"enable-command-block": "true"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()

	hold := make(chan struct{})
	before := 0
	f.rt.Set(func(r *runtime.Fake) {
		r.Hold = hold
		before = len(r.Calls)
	})
	if err := f.mgr.Restart(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		stopping := false
		f.rt.Set(func(r *runtime.Fake) {
			for _, call := range r.Calls[before:] {
				stopping = stopping || call == "halt "+f.mgr.ContainerName(sv.ID)
			}
		})
		if stopping {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("restart did not reach the graceful stop")
		}
		time.Sleep(2 * time.Millisecond)
	}
	set.AllowCommandBlocks = false
	if _, err := f.st.SaveSettings(ctx, store.Actor{Name: "parent"}, set); err != nil {
		t.Fatal(err)
	}
	f.rt.Set(func(r *runtime.Fake) { r.Hold = nil })
	close(hold)
	f.settle()

	spec, running, ok := f.rt.Container(f.mgr.ContainerName(sv.ID))
	if !ok || !running {
		t.Fatalf("replacement container: exists %v, running %v", ok, running)
	}
	properties := envOf(spec)["CUSTOM_SERVER_PROPERTIES"]
	if !strings.Contains(properties, "\nenable-command-block=false\n") {
		t.Fatalf("closed command-block gate was not applied: %q", properties)
	}
}
