package runtime

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// apiVersion is the Engine API version Blockyard speaks. Docker 23 and
// newer serve it.
const apiVersion = "v1.42"

// maxLogBytes caps how much log text one Logs call reads.
const maxLogBytes = 1 << 20

// Docker talks to a Docker Engine over its unix socket.
type Docker struct {
	hc *http.Client
}

// NewDocker returns a client for the Engine socket at path, for example
// /var/run/docker.sock.
func NewDocker(socketPath string) *Docker {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		},
		MaxIdleConns:    4,
		IdleConnTimeout: 30 * time.Second,
	}
	return &Docker{hc: &http.Client{Transport: tr}}
}

// apiError is an Engine API answer that is not a success.
type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return fmt.Sprintf("docker: %d %s", e.status, e.msg) }

func statusOf(err error) int {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.status
	}
	return 0
}

// do sends one request and returns the response when its status is in ok.
// The caller closes the body. A transport failure is ErrUnavailable.
func (d *Docker) do(ctx context.Context, method, path string, query url.Values, body any, ok ...int) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	u := "http://docker/" + apiVersion + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	for _, s := range ok {
		if resp.StatusCode == s {
			return resp, nil
		}
	}
	defer resp.Body.Close()
	var msg struct {
		Message string `json:"message"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if json.Unmarshal(raw, &msg) != nil || msg.Message == "" {
		msg.Message = strings.TrimSpace(string(raw))
	}
	return nil, &apiError{status: resp.StatusCode, msg: msg.Message}
}

func drain(resp *http.Response) {
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
}

// Ping reports whether the Engine answers.
func (d *Docker) Ping(ctx context.Context) error {
	resp, err := d.do(ctx, http.MethodGet, "/_ping", nil, nil, http.StatusOK)
	if err != nil {
		if statusOf(err) != 0 {
			return fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		return err
	}
	drain(resp)
	return nil
}

// splitImage separates "repo:tag" into its parts. A reference without a tag
// means "latest".
func splitImage(image string) (repo, tag string) {
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		return image[:i], image[i+1:]
	}
	return image, "latest"
}

// EnsureImage pulls the image when the host does not have it. A pull can
// take minutes; ctx bounds it.
func (d *Docker) EnsureImage(ctx context.Context, image string) error {
	// Look the image up under its full name: "repo" alone means "repo:latest".
	repo, tag := splitImage(image)
	image = repo + ":" + tag
	resp, err := d.do(ctx, http.MethodGet, "/images/"+image+"/json", nil, nil, http.StatusOK)
	if err == nil {
		drain(resp)
		return nil
	}
	if statusOf(err) != http.StatusNotFound {
		return err
	}
	resp, err = d.do(ctx, http.MethodPost, "/images/create", url.Values{"fromImage": {repo}, "tag": {tag}}, nil, http.StatusOK)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// The pull reports progress as a stream of JSON objects and reports a
	// failure inside that stream, with status 200.
	dec := json.NewDecoder(resp.Body)
	for {
		var ev struct {
			Error string `json:"error"`
		}
		if err := dec.Decode(&ev); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("docker: read pull progress: %w", err)
		}
		if ev.Error != "" {
			return fmt.Errorf("docker: pull %s: %s", image, ev.Error)
		}
	}
	// A stream that ended early is not proof of a pull: look again.
	resp, err = d.do(ctx, http.MethodGet, "/images/"+image+"/json", nil, nil, http.StatusOK)
	if err != nil {
		return fmt.Errorf("docker: image %s is still absent after the pull: %w", image, err)
	}
	drain(resp)
	return nil
}

// Run creates and starts a container. The caller must remove any old
// container first; removal belongs to the server manager because it must
// drain the container's chat log before the log disappears.
func (d *Docker) Run(ctx context.Context, spec Spec) error {
	if spec.Name == "" || spec.Image == "" {
		return errors.New("docker: a container needs a name and an image")
	}
	if err := checkFiles(spec); err != nil {
		return err
	}
	if spec.Volume != "" {
		resp, err := d.do(ctx, http.MethodPost, "/volumes/create", nil,
			map[string]any{"Name": spec.Volume, "Labels": spec.Labels}, http.StatusCreated, http.StatusOK)
		if err != nil {
			return err
		}
		drain(resp)
	}
	exposed := map[string]any{}
	bindings := map[string]any{}
	for _, p := range spec.Ports {
		key := fmt.Sprintf("%d/%s", p.Container, p.Proto)
		exposed[key] = struct{}{}
		bindings[key] = []map[string]string{{"HostPort": strconv.Itoa(p.Host)}}
	}
	host := map[string]any{
		"PortBindings":  bindings,
		"RestartPolicy": map[string]any{"Name": "unless-stopped"},
		// Without a cap a server's console log grows until the disk is full.
		"LogConfig": map[string]any{"Type": "json-file", "Config": map[string]string{"max-size": "20m", "max-file": "3"}},
	}
	if spec.MemoryBytes > 0 {
		host["Memory"] = spec.MemoryBytes
		host["MemorySwap"] = spec.MemoryBytes // no swap on top of the limit
	}
	if spec.Volume != "" {
		host["Mounts"] = []map[string]any{{"Type": "volume", "Source": spec.Volume, "Target": spec.MountPath}}
	}
	body := map[string]any{
		"Image":        spec.Image,
		"Env":          spec.Env,
		"Labels":       spec.Labels,
		"ExposedPorts": exposed,
		"Tty":          false,
		"OpenStdin":    false,
		"HostConfig":   host,
	}
	if spec.StopTimeout > 0 {
		body["StopTimeout"] = int(spec.StopTimeout.Seconds())
	}
	resp, err := d.do(ctx, http.MethodPost, "/containers/create", url.Values{"name": {spec.Name}}, body, http.StatusCreated)
	if err != nil {
		return err
	}
	drain(resp)
	if len(spec.Files) > 0 {
		if err := d.putFiles(ctx, spec); err != nil {
			return err
		}
	}
	resp, err = d.do(ctx, http.MethodPost, "/containers/"+spec.Name+"/start", nil, nil, http.StatusNoContent, http.StatusNotModified)
	if err != nil {
		// Keep the container. A failed response does not prove that the
		// Engine did not start it, and deleting it here would discard any
		// log it wrote without the manager's drain step. The next converge
		// stops, drains and removes it before retrying.
		return err
	}
	drain(resp)
	return nil
}

// remove force-removes a container. A missing one is not an error.
func (d *Docker) remove(ctx context.Context, name string) error {
	resp, err := d.do(ctx, http.MethodDelete, "/containers/"+name, url.Values{"force": {"1"}}, nil,
		http.StatusNoContent, http.StatusNotFound)
	if err != nil {
		return err
	}
	drain(resp)
	return nil
}

// checkFiles refuses file names that could land outside FilesDir.
func checkFiles(spec Spec) error {
	if len(spec.Files) == 0 {
		return nil
	}
	if dir := spec.FilesDir; dir == "" || strings.ContainsAny(dir, `/\`) || dir == "." || dir == ".." {
		return errors.New("docker: files need one plain directory name")
	}
	for _, f := range spec.Files {
		if f.Name == "" || strings.ContainsAny(f.Name, `/\`) || f.Name == "." || f.Name == ".." {
			return fmt.Errorf("docker: %q is not a plain file name", f.Name)
		}
	}
	return nil
}

// putFiles copies spec.Files into the created container as a tar stream.
func (d *Docker) putFiles(ctx context.Context, spec Spec) error {
	dir := spec.FilesDir
	pr, pw := io.Pipe()
	go func() {
		tw := tar.NewWriter(pw)
		err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: dir + "/", Mode: 0o755})
		for _, f := range spec.Files {
			if err != nil {
				break
			}
			err = tarFile(tw, dir+"/"+f.Name, f.HostPath)
		}
		if err == nil {
			err = tw.Close()
		}
		pw.CloseWithError(err)
	}()
	u := "http://docker/" + apiVersion + "/containers/" + spec.Name + "/archive?" + url.Values{"path": {"/"}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, pr)
	if err != nil {
		pr.Close()
		return err
	}
	req.Header.Set("Content-Type", "application/x-tar")
	resp, err := d.hc.Do(req)
	if err != nil {
		pr.Close()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// A file that cannot be read ends the stream with its own error.
		var perr *os.PathError
		if errors.As(err, &perr) {
			return fmt.Errorf("docker: add-on file: %w", perr)
		}
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return &apiError{status: resp.StatusCode, msg: strings.TrimSpace(string(raw))}
	}
	drain(resp)
	return nil
}

func tarFile(tw *tar.Writer, name, hostPath string) error {
	f, err := os.Open(hostPath)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return &os.PathError{Op: "read", Path: hostPath, Err: errors.New("not a regular file")}
	}
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: st.Size(), ModTime: st.ModTime()}); err != nil {
		return err
	}
	_, err = io.Copy(tw, io.LimitReader(f, st.Size()))
	return err
}

// Halt stops the container and keeps it.
func (d *Docker) Halt(ctx context.Context, name string, timeout time.Duration) error {
	q := url.Values{"t": {strconv.Itoa(int(timeout.Seconds()))}}
	resp, err := d.do(ctx, http.MethodPost, "/containers/"+name+"/stop", q, nil,
		http.StatusNoContent, http.StatusNotModified, http.StatusNotFound)
	if err != nil {
		return err
	}
	drain(resp)
	return nil
}

// Stop stops the container and removes it.
func (d *Docker) Stop(ctx context.Context, name string, timeout time.Duration) error {
	if err := d.Halt(ctx, name, timeout); err != nil {
		return err
	}
	return d.remove(ctx, name)
}

// maxLogLineBytes caps one streamed log line. Longer lines are cut.
const maxLogLineBytes = 64 << 10

// LogsSince streams the container's log lines with the Engine's timestamps.
func (d *Docker) LogsSince(ctx context.Context, name string, since time.Time, follow bool, fn func(LogLine) error) error {
	q := url.Values{"stdout": {"1"}, "stderr": {"1"}, "timestamps": {"1"}}
	if follow {
		q.Set("follow", "1")
	}
	if !since.IsZero() {
		// The Engine takes whole seconds here; the exact cut is made below.
		q.Set("since", strconv.FormatInt(since.Unix(), 10))
	}
	resp, err := d.do(ctx, http.MethodGet, "/containers/"+name+"/logs", q, nil, http.StatusOK)
	if err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil
		}
		return err
	}
	defer resp.Body.Close()
	// Each of the two streams (stdout, stderr) is cut into lines by itself.
	var pending [3][]byte
	emit := func(raw []byte) error {
		line := strings.TrimRight(string(raw), "\r")
		stamp, text, ok := strings.Cut(line, " ")
		if !ok {
			stamp, text = line, ""
		}
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			return nil // not a stamped line: the rest of a line that was cut
		}
		if at.Before(since) {
			return nil
		}
		return fn(LogLine{At: at, Text: text})
	}
	hdr := make([]byte, 8)
	for {
		if _, err := io.ReadFull(resp.Body, hdr); err != nil {
			if errors.Is(err, io.EOF) {
				// The log ended. A last line without a line end is still
				// a line.
				for i := range pending {
					if len(pending[i]) > 0 {
						if err := emit(pending[i]); err != nil {
							return err
						}
					}
				}
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		if hdr[0] > 2 || hdr[1] != 0 || hdr[2] != 0 || hdr[3] != 0 {
			return errors.New("docker: log stream is not in the framed format")
		}
		n := int64(binary.BigEndian.Uint32(hdr[4:]))
		buf := &pending[hdr[0]]
		for n > 0 {
			chunk := make([]byte, min(n, 32<<10))
			if _, err := io.ReadFull(resp.Body, chunk); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return fmt.Errorf("%w: %v", ErrUnavailable, err)
			}
			n -= int64(len(chunk))
			for {
				i := bytes.IndexByte(chunk, '\n')
				if i < 0 {
					break
				}
				*buf = append(*buf, chunk[:i]...)
				if err := emit(*buf); err != nil {
					return err
				}
				*buf = (*buf)[:0]
				chunk = chunk[i+1:]
			}
			if room := maxLogLineBytes - len(*buf); room > 0 {
				*buf = append(*buf, chunk[:min(len(chunk), room)]...)
			}
		}
	}
}

// State reports on a container.
func (d *Docker) State(ctx context.Context, name string) (State, error) {
	resp, err := d.do(ctx, http.MethodGet, "/containers/"+name+"/json", nil, nil, http.StatusOK)
	if err != nil {
		if statusOf(err) == http.StatusNotFound {
			return State{}, nil
		}
		return State{}, err
	}
	defer resp.Body.Close()
	var v struct {
		RestartCount int
		State        struct {
			Running    bool
			Restarting bool
			ExitCode   int
			StartedAt  string
			Health     *struct{ Status string }
		}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&v); err != nil {
		return State{}, fmt.Errorf("docker: read container state: %w", err)
	}
	st := State{Exists: true, Running: v.State.Running, ExitCode: v.State.ExitCode,
		Restarts: v.RestartCount, Restarting: v.State.Restarting}
	if t, err := time.Parse(time.RFC3339Nano, v.State.StartedAt); err == nil {
		st.StartedAt = t
	}
	if v.State.Running && v.State.Health != nil {
		st.Health = v.State.Health.Status
	}
	return st, nil
}

// Logs returns the newest lines of the container's output.
func (d *Docker) Logs(ctx context.Context, name string, tail int) ([]string, error) {
	q := url.Values{"stdout": {"1"}, "stderr": {"1"}, "tail": {strconv.Itoa(tail)}}
	resp, err := d.do(ctx, http.MethodGet, "/containers/"+name+"/logs", q, nil, http.StatusOK)
	if err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}
	defer resp.Body.Close()
	text, err := demux(io.LimitReader(resp.Body, maxLogBytes))
	if err != nil {
		return nil, err
	}
	var lines []string
	sc := bufio.NewScanner(bytes.NewReader(text))
	sc.Buffer(make([]byte, 0, 64<<10), maxLogBytes)
	for sc.Scan() {
		lines = append(lines, strings.TrimRight(sc.Text(), "\r"))
	}
	if len(lines) > tail {
		lines = lines[len(lines)-tail:]
	}
	return lines, sc.Err()
}

// demux joins the frames of a container log stream. Without a TTY the
// Engine prefixes each chunk with 8 bytes: the stream number, three zero
// bytes, and the chunk length. A stream cut off by the size cap is not an
// error: the complete frames before the cut are returned.
func demux(r io.Reader) ([]byte, error) {
	var out bytes.Buffer
	hdr := make([]byte, 8)
	for {
		if _, err := io.ReadFull(r, hdr); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return out.Bytes(), nil
			}
			return nil, err
		}
		if hdr[0] > 2 || hdr[1] != 0 || hdr[2] != 0 || hdr[3] != 0 {
			return nil, errors.New("docker: log stream is not in the framed format")
		}
		n := int64(binary.BigEndian.Uint32(hdr[4:]))
		if _, err := io.CopyN(&out, r, n); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return out.Bytes(), nil
			}
			return nil, err
		}
	}
}

// RemoveVolume deletes a named volume. A missing one is not an error.
func (d *Docker) RemoveVolume(ctx context.Context, name string) error {
	resp, err := d.do(ctx, http.MethodDelete, "/volumes/"+name, nil, nil, http.StatusNoContent, http.StatusNotFound)
	if err != nil {
		return err
	}
	drain(resp)
	return nil
}
