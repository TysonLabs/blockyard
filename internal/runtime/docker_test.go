package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// engine is a stand-in for the Docker Engine API on a unix socket.
type engine struct {
	raw      []byte // the body of the last PUT
	mu       sync.Mutex
	requests []string
	bodies   map[string]map[string]any
	handler  func(w http.ResponseWriter, r *http.Request) bool
}

func startEngine(t *testing.T) (*engine, *Docker) {
	t.Helper()
	// A short path: unix socket paths are limited to about 100 bytes.
	dir, err := os.MkdirTemp("/tmp", "by")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("cannot listen on a unix socket here: %v", err)
	}
	e := &engine{bodies: map[string]map[string]any{}}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.RequestURI()
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		json.Unmarshal(raw, &body)
		e.mu.Lock()
		if r.Method == http.MethodPut {
			e.raw = raw
		}
		e.requests = append(e.requests, key)
		e.bodies[key] = body
		h := e.handler
		e.mu.Unlock()
		if h != nil && h(w, r) {
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return e, NewDocker(sock)
}

func (e *engine) seen() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.requests...)
}

func frame(stream byte, text string) []byte {
	h := make([]byte, 8)
	h[0] = stream
	binary.BigEndian.PutUint32(h[4:], uint32(len(text)))
	return append(h, text...)
}

func TestDocker_RunSendsTheWholeSpec(t *testing.T) {
	e, d := startEngine(t)
	e.handler = func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case strings.HasSuffix(r.URL.Path, "/volumes/create"), strings.HasSuffix(r.URL.Path, "/containers/create"):
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"Id":"abc"}`))
			return true
		}
		return false
	}
	spec := Spec{
		Name: "blockyard-ab12cd34-7", Image: "itzg/minecraft-server:stable",
		Env: []string{"EULA=TRUE", "MOTD=Hello; $(reboot) `id`"}, Labels: map[string]string{"k": "v"},
		MemoryBytes: 3 << 30, Ports: []Port{{Host: 25570, Container: 25565, Proto: "tcp"}},
		Volume: "blockyard-ab12cd34-7-data", MountPath: "/data", StopTimeout: 90 * time.Second,
	}
	if err := d.Run(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"POST /" + apiVersion + "/volumes/create",
		"POST /" + apiVersion + "/containers/create?name=blockyard-ab12cd34-7",
		"POST /" + apiVersion + "/containers/blockyard-ab12cd34-7/start",
	}
	if got := e.seen(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	body := e.bodies[want[1]]
	host := body["HostConfig"].(map[string]any)
	env := body["Env"].([]any)
	// The value reaches the Engine as one string: nothing splits or runs it.
	if body["Image"] != spec.Image || env[1] != "MOTD=Hello; $(reboot) `id`" || body["Tty"] != false || body["StopTimeout"] != float64(90) {
		t.Errorf("create body = %v", body)
	}
	if host["Memory"] != float64(3<<30) || host["MemorySwap"] != float64(3<<30) {
		t.Errorf("memory limits = %v / %v", host["Memory"], host["MemorySwap"])
	}
	if host["RestartPolicy"].(map[string]any)["Name"] != "unless-stopped" {
		t.Errorf("restart policy = %v", host["RestartPolicy"])
	}
	binding := host["PortBindings"].(map[string]any)["25565/tcp"].([]any)[0].(map[string]any)
	if binding["HostPort"] != "25570" {
		t.Errorf("port binding = %v", binding)
	}
	mount := host["Mounts"].([]any)[0].(map[string]any)
	if mount["Type"] != "volume" || mount["Source"] != spec.Volume || mount["Target"] != "/data" {
		t.Errorf("mount = %v", mount)
	}
}

func TestDocker_RunThatCannotStartKeepsContainerForManagerDrain(t *testing.T) {
	e, d := startEngine(t)
	e.handler = func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case strings.HasSuffix(r.URL.Path, "/create"):
			w.WriteHeader(http.StatusCreated)
			return true
		case strings.HasSuffix(r.URL.Path, "/start"):
			w.WriteHeader(http.StatusInternalServerError)
			w.Write([]byte(`{"message":"port is already allocated"}`))
			return true
		}
		return false
	}
	err := d.Run(context.Background(), Spec{Name: "c1", Image: "img"})
	if err == nil || !strings.Contains(err.Error(), "port is already allocated") || errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	got := e.seen()
	for _, request := range got {
		if strings.HasPrefix(request, "DELETE ") {
			t.Fatalf("Run bypassed the manager's archive drain: %q", request)
		}
	}
}

func TestDocker_StateStopLogsAndVolume(t *testing.T) {
	e, d := startEngine(t)
	ctx := context.Background()
	e.handler = func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/gone/json"), strings.HasSuffix(r.URL.Path, "/containers/gone/stop"),
			strings.HasSuffix(r.URL.Path, "/containers/gone/logs"):
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"message":"No such container: gone"}`))
		case strings.HasSuffix(r.URL.Path, "/containers/up/json"):
			w.Write([]byte(`{"State":{"Running":true,"ExitCode":0,"StartedAt":"2026-12-11T10:00:00.5Z","Health":{"Status":"starting"}}}`))
		case strings.HasSuffix(r.URL.Path, "/containers/dead/json"):
			w.Write([]byte(`{"RestartCount":4,"State":{"Running":false,"Restarting":true,"ExitCode":137,"Health":{"Status":"unhealthy"}}}`))
		case strings.HasSuffix(r.URL.Path, "/containers/broken/json"):
			w.WriteHeader(http.StatusInternalServerError)
		case strings.HasSuffix(r.URL.Path, "/containers/up/logs"):
			var b bytes.Buffer
			b.Write(frame(1, "[12:00:00 INFO]: <Steve> hi\n[12:00:01 INFO]: <Alex> <script>x</script>\r\n"))
			b.Write(frame(2, "a warning\n"))
			b.Write(frame(1, "last line"))
			w.Write(b.Bytes())
		default:
			return false
		}
		return true
	}

	if st, err := d.State(ctx, "gone"); err != nil || st.Exists {
		t.Fatalf("missing container: %+v, %v", st, err)
	}
	st, err := d.State(ctx, "up")
	if err != nil || !st.Exists || !st.Running || st.Health != "starting" || st.StartedAt.IsZero() {
		t.Fatalf("running container: %+v, %v", st, err)
	}
	st, err = d.State(ctx, "dead")
	if err != nil || !st.Exists || st.Running || st.ExitCode != 137 || st.Health != "" || st.Restarts != 4 || !st.Restarting {
		t.Fatalf("exited container: %+v, %v", st, err)
	}
	// An error answer is an error, never "the container does not exist".
	if st, err := d.State(ctx, "broken"); err == nil {
		t.Fatalf("a failed inspect was read as %+v", st)
	}

	if err := d.Stop(ctx, "gone", 90*time.Second); err != nil {
		t.Fatalf("stop of a missing container: %v", err)
	}
	if !strings.Contains(strings.Join(e.seen(), "\n"), "/containers/gone/stop?t=90") {
		t.Fatalf("stop did not pass the grace period: %v", e.seen())
	}

	lines, err := d.Logs(ctx, "up", 3)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(lines, "|") != "[12:00:01 INFO]: <Alex> <script>x</script>|a warning|last line" {
		t.Fatalf("log lines = %q", lines)
	}
	if lines, err := d.Logs(ctx, "gone", 10); err != nil || lines != nil {
		t.Fatalf("logs of a missing container: %q, %v", lines, err)
	}
	if err := d.RemoveVolume(ctx, "v1"); err != nil {
		t.Fatal(err)
	}
}

func TestDocker_EnsureImagePullsOnlyWhenAbsentAndReadsStreamErrors(t *testing.T) {
	e, d := startEngine(t)
	ctx := context.Background()
	have := map[string]bool{"itzg/minecraft-server:stable": true}
	pullErr := ""
	e.handler = func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case strings.HasSuffix(r.URL.Path, "/json") && strings.Contains(r.URL.Path, "/images/"):
			name := strings.TrimSuffix(strings.SplitN(r.URL.Path, "/images/", 2)[1], "/json")
			if !have[name] {
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"message":"No such image"}`))
				return true
			}
			w.Write([]byte(`{}`))
		case strings.HasSuffix(r.URL.Path, "/images/create"):
			q := r.URL.Query()
			io.WriteString(w, `{"status":"Pulling from `+q.Get("fromImage")+`"}`+"\n")
			if pullErr != "" {
				io.WriteString(w, `{"error":"`+pullErr+`"}`+"\n")
				return true
			}
			have[q.Get("fromImage")+":"+q.Get("tag")] = true
			io.WriteString(w, `{"status":"Downloaded"}`+"\n")
		default:
			return false
		}
		return true
	}

	if err := d.EnsureImage(ctx, "itzg/minecraft-server:stable"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(e.seen(), "\n"); strings.Contains(got, "images/create") {
		t.Fatalf("pulled an image the host already has:\n%s", got)
	}
	if err := d.EnsureImage(ctx, "registry.example:5000/mc/server"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(e.seen(), "\n"); !strings.Contains(got, "fromImage=registry.example%3A5000%2Fmc%2Fserver&tag=latest") {
		t.Fatalf("pull request:\n%s", got)
	}
	// The Engine answers 200 and reports the failure inside the stream.
	pullErr = "manifest unknown"
	if err := d.EnsureImage(ctx, "itzg/minecraft-server:nope"); err == nil || !strings.Contains(err.Error(), "manifest unknown") {
		t.Fatalf("a failed pull was read as success: %v", err)
	}
}

func TestDocker_NoSocketIsUnavailable(t *testing.T) {
	d := NewDocker(filepath.Join(t.TempDir(), "no.sock"))
	ctx := context.Background()
	if err := d.Ping(ctx); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("ping: %v", err)
	}
	if _, err := d.State(ctx, "c"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("state must be an error when the Engine is away, got %v", err)
	}
	if err := d.Run(ctx, Spec{Name: "c", Image: "i"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("run: %v", err)
	}
}

func TestDemux_RefusesUnframedText(t *testing.T) {
	if _, err := demux(strings.NewReader("plain text that is not framed at all")); err == nil {
		t.Fatal("unframed text was accepted")
	}
	// A stream cut inside a frame keeps the part that arrived.
	cut := append(frame(1, "whole\n"), frame(1, "partial line")[:12]...)
	out, err := demux(bytes.NewReader(cut))
	if err != nil || string(out) != "whole\npart" {
		t.Fatalf("cut stream = %q, %v", out, err)
	}
}

func TestDocker_LogsSinceCutsLinesAndKeepsTheirTimes(t *testing.T) {
	e, d := startEngine(t)
	ctx := context.Background()
	var query string
	e.handler = func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/gone/logs"):
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"message":"No such container: gone"}`))
		case strings.HasSuffix(r.URL.Path, "/containers/up/logs"):
			query = r.URL.RawQuery
			// One line before the cut, one line split over two frames, a
			// line on the other stream in between, and two lines in one frame.
			w.Write(frame(1, "2026-12-11T10:00:00.100000000Z too old\n"))
			w.Write(frame(1, "2026-12-11T10:00:01.000000001Z [10:00:01 INFO]: <Steve> hel"))
			w.Write(frame(2, "2026-12-11T10:00:01.500000000Z on stderr\n"))
			w.Write(frame(1, "lo\r\n"))
			w.Write(frame(1, "2026-12-11T10:00:02Z two\n2026-12-11T10:00:03Z three\nno stamp here\n"))
			w.Write(frame(1, "2026-12-11T10:00:04Z cut off without a line end"))
		default:
			return false
		}
		return true
	}
	since := time.Date(2026, 12, 11, 10, 0, 1, 1, time.UTC)
	var got []string
	err := d.LogsSince(ctx, "up", since, false, func(l LogLine) error {
		got = append(got, l.At.UTC().Format("05.000000000")+" "+l.Text)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"01.500000000 on stderr", "01.000000001 [10:00:01 INFO]: <Steve> hello", "02.000000000 two", "03.000000000 three", "04.000000000 cut off without a line end"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("lines:\n got %q\nwant %q", got, want)
	}
	if !strings.Contains(query, "timestamps=1") || !strings.Contains(query, "since=1796983201") || strings.Contains(query, "follow") {
		t.Errorf("query = %q", query)
	}
	// A missing container has no lines and is not an error.
	if err := d.LogsSince(ctx, "gone", time.Time{}, true, func(LogLine) error { t.Error("line from a missing container"); return nil }); err != nil {
		t.Fatalf("missing container: %v", err)
	}
	// The callback's error stops the stream and comes back.
	stop := errors.New("stop")
	if err := d.LogsSince(ctx, "up", time.Time{}, false, func(LogLine) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("callback error = %v", err)
	}
	// Halt stops and does not remove.
	if err := d.Halt(ctx, "up", 90*time.Second); err != nil {
		t.Fatal(err)
	}
	for _, r := range e.seen() {
		if strings.HasPrefix(r, "DELETE") {
			t.Errorf("Halt removed the container: %s", r)
		}
	}
}

func TestDocker_LogsSinceRejectsTruncatedFrames(t *testing.T) {
	e, d := startEngine(t)
	e.handler = func(w http.ResponseWriter, r *http.Request) bool {
		var body []byte
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/header/logs"):
			body = frame(1, "2026-12-11T10:00:00Z line\n")[:4]
		case strings.HasSuffix(r.URL.Path, "/containers/payload/logs"):
			body = frame(1, "2026-12-11T10:00:00Z line\n")
			body = body[:len(body)-3]
		default:
			return false
		}
		w.Write(body)
		return true
	}
	for _, name := range []string{"header", "payload"} {
		err := d.LogsSince(context.Background(), name, time.Time{}, false, func(LogLine) error {
			t.Fatal("a line was emitted from a truncated frame")
			return nil
		})
		if !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s truncation = %v, want ErrUnavailable", name, err)
		}
	}
}

func TestDocker_RunCopiesFilesInBeforeTheStart(t *testing.T) {
	e, d := startEngine(t)
	dir := t.TempDir()
	jar := filepath.Join(dir, "abc.jar")
	if err := os.WriteFile(jar, []byte("PK-plugin"), 0o600); err != nil {
		t.Fatal(err)
	}
	putStatus := http.StatusOK
	e.handler = func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.Method == http.MethodPut:
			w.WriteHeader(putStatus)
			return true
		case strings.HasSuffix(r.URL.Path, "/containers/create"):
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"Id":"x"}`))
			return true
		}
		return false
	}
	ctx := context.Background()
	spec := Spec{Name: "c1", Image: "img:1", FilesDir: "blockyard-addons", Files: []File{{Name: "by7-LuckPerms.jar", HostPath: jar}}}
	if err := d.Run(ctx, spec); err != nil {
		t.Fatal(err)
	}
	index := func(part string) int {
		for i, r := range e.seen() {
			if strings.Contains(r, part) {
				return i
			}
		}
		return -1
	}
	create, put, start := index("/containers/create"), index("PUT /"+apiVersion+"/containers/c1/archive?path=%2F"), index("/containers/c1/start")
	if !(create >= 0 && create < put && put < start) {
		t.Fatalf("order: create %d, file copy %d, start %d in %v", create, put, start, e.seen())
	}
	// The stream is a tar with the directory and the file, readable by
	// the server's user.
	e.mu.Lock()
	raw := e.raw
	e.mu.Unlock()
	tr := tar.NewReader(bytes.NewReader(raw))
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
		if h.Typeflag == tar.TypeReg {
			body, _ := io.ReadAll(tr)
			if string(body) != "PK-plugin" || h.Mode != 0o644 {
				t.Errorf("file %s: %q mode %o", h.Name, body, h.Mode)
			}
		}
	}
	if strings.Join(names, " ") != "blockyard-addons/ blockyard-addons/by7-LuckPerms.jar" {
		t.Errorf("tar entries = %v", names)
	}

	// A failed copy is an error, and the server does not start without
	// its files.
	putStatus = http.StatusInternalServerError
	spec.Name = "c2"
	if err := d.Run(ctx, spec); err == nil {
		t.Fatal("a failed file copy was taken as success")
	}
	if index("/containers/c2/start") >= 0 {
		t.Fatal("the container was started after its file copy failed")
	}
	// So is a file that is not there.
	putStatus = http.StatusOK
	spec.Name = "c3"
	spec.Files = []File{{Name: "gone.jar", HostPath: filepath.Join(dir, "gone.jar")}}
	if err := d.Run(ctx, spec); err == nil || index("/containers/c3/start") >= 0 {
		t.Fatalf("a missing file: err %v, started %v", err, index("/containers/c3/start") >= 0)
	}

	// Names that could leave the directory are refused before any request.
	for _, bad := range []Spec{
		{Name: "c4", Image: "img:1", FilesDir: "a/b", Files: []File{{Name: "x.jar", HostPath: jar}}},
		{Name: "c4", Image: "img:1", FilesDir: "ok", Files: []File{{Name: "../x.jar", HostPath: jar}}},
		{Name: "c4", Image: "img:1", FilesDir: "ok", Files: []File{{Name: "", HostPath: jar}}},
	} {
		if err := d.Run(ctx, bad); err == nil {
			t.Errorf("Run accepted files %+v in %q", bad.Files, bad.FilesDir)
		}
	}
	if index("/containers/c4/start") >= 0 {
		t.Error("a container with refused file names was started")
	}
}
