package modrinth

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

// stand returns a client whose catalogue and file host are a test server.
func stand(t *testing.T, h http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	ts := httptest.NewTLSServer(h)
	t.Cleanup(ts.Close)
	c := New("test")
	c.api = ts.URL
	c.hc = ts.Client()
	c.hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	host := strings.TrimPrefix(ts.URL, "https://")
	c.allowHost = func(h string) bool { return h == host }
	return c, ts
}

func sum(b []byte) string { s := sha512.Sum512(b); return hex.EncodeToString(s[:]) }

func TestSearchAndVersions(t *testing.T) {
	var gotQuery url.Values
	var gotUA string
	c, _ := stand(t, func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		switch {
		case r.URL.Path == "/search":
			gotQuery = r.URL.Query()
			w.Write([]byte(`{"hits":[{"project_id":"Vebnzrzj","slug":"luckperms","title":"LuckPerms","author":"lucko","description":"perms","license":"MIT","downloads":5},{"project_id":"../evil","title":"bad id"}]}`))
		case r.URL.Path == "/project/Vebnzrzj/version":
			w.Write([]byte(`[
			 {"id":"kDV5uNjT","project_id":"Vebnzrzj","version_number":"5.5","version_type":"release","loaders":["paper"],"game_versions":["1.21.4"],
			  "files":[{"filename":"other.jar","url":"https://cdn.modrinth.com/o.jar","size":3,"primary":false,"hashes":{"sha512":"` + strings.Repeat("a", 128) + `"}},
			           {"filename":"LuckPerms.jar","url":"https://cdn.modrinth.com/l.jar","size":9,"primary":true,"hashes":{"sha512":"` + strings.Repeat("B", 128) + `"}}]},
			 {"id":"elsewhere","project_id":"Vebnzrzj","loaders":["paper"],"files":[{"filename":"x.jar","url":"http://evil.example/x.jar","size":9,"primary":true,"hashes":{"sha512":"` + strings.Repeat("c", 128) + `"}}]},
			 {"id":"nofile01","project_id":"Vebnzrzj","loaders":["paper"],"files":[]},
			 {"id":"wrongldr","project_id":"Vebnzrzj","loaders":["fabric"],"files":[{"filename":"f.jar","url":"https://cdn.modrinth.com/f.jar","size":9,"primary":true,"hashes":{"sha512":"` + strings.Repeat("d", 128) + `"}}]}
			]`))
		case r.URL.Path == "/project/Missing1/version":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	c.allowHost = func(h string) bool { return h == "cdn.modrinth.com" }
	ctx := context.Background()
	hits, err := c.Search(ctx, "luck perms", "paper", "1.21.4")
	if err != nil || len(hits) != 1 || hits[0].ID != "Vebnzrzj" || hits[0].Author != "lucko" {
		t.Fatalf("Search = %+v, %v", hits, err)
	}
	if f := gotQuery.Get("facets"); !strings.Contains(f, `"categories:paper"`) || !strings.Contains(f, `"versions:1.21.4"`) || !strings.Contains(f, "server_side:required") {
		t.Errorf("facets = %s", f)
	}
	if !strings.HasPrefix(gotUA, "TysonLabs/blockyard/") {
		t.Errorf("User-Agent = %q", gotUA)
	}
	vs, err := c.Versions(ctx, "Vebnzrzj", "paper", "")
	if err != nil || len(vs) != 1 {
		t.Fatalf("Versions = %+v, %v; want only the one usable paper version", vs, err)
	}
	if v := vs[0]; v.Filename != "LuckPerms.jar" || v.SHA512 != strings.Repeat("b", 128) || v.Size != 9 {
		t.Errorf("version = %+v; want the primary file with a lower-case checksum", v)
	}
	if _, err := c.Versions(ctx, "Missing1", "paper", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing project = %v", err)
	}
	if _, err := c.Versions(ctx, "Broken01", "paper", ""); !errors.Is(err, ErrUnavailable) {
		t.Errorf("server error = %v; want ErrUnavailable, not an empty list", err)
	}
	for _, bad := range [][3]string{{"../x", "paper", ""}, {"Vebnzrzj", "forge", ""}, {"Vebnzrzj", "paper", "1.21;x"}} {
		if _, err := c.Versions(ctx, bad[0], bad[1], bad[2]); !errors.Is(err, ErrBadInput) {
			t.Errorf("Versions(%v) = %v, want ErrBadInput", bad, err)
		}
	}
	if _, err := c.Search(ctx, "x", "bukkit", ""); !errors.Is(err, ErrBadInput) {
		t.Errorf("Search with a bad loader = %v", err)
	}
}

func TestDownload_KeepsOnlyTheExactFile(t *testing.T) {
	good := []byte("PK-a-jar-file")
	hits := 0
	c, ts := stand(t, func(w http.ResponseWriter, r *http.Request) {
		hits++
		switch r.URL.Path {
		case "/good.jar":
			w.Write(good)
		case "/long.jar":
			w.Write(append(append([]byte{}, good...), "extra"...))
		case "/redirect.jar":
			http.Redirect(w, r, "/good.jar", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ctx := context.Background()
	dir := t.TempDir()
	size := int64(len(good))
	files := func() int { left, _ := os.ReadDir(dir); return len(left) }

	refused := map[string]struct {
		url  string
		sum  string
		size int64
		max  int64
		want error
	}{
		"another host":        {"https://evil.example/good.jar", sum(good), size, 1 << 20, ErrBadInput},
		"plain http":          {strings.Replace(ts.URL, "https://", "http://", 1) + "/good.jar", sum(good), size, 1 << 20, ErrBadInput},
		"user in the url":     {strings.Replace(ts.URL, "https://", "https://u@", 1) + "/good.jar", sum(good), size, 1 << 20, ErrBadInput},
		"over the size limit": {ts.URL + "/good.jar", sum(good), size, 4, ErrBadInput},
		"wrong checksum":      {ts.URL + "/good.jar", sum([]byte("other")), size, 1 << 20, ErrBadFile},
		"longer than said":    {ts.URL + "/long.jar", sum(good), size, 1 << 20, ErrBadFile},
		"shorter than said":   {ts.URL + "/good.jar", sum(good), size + 5, 1 << 20, ErrBadFile},
		"a redirect":          {ts.URL + "/redirect.jar", sum(good), size, 1 << 20, ErrUnavailable},
		"missing":             {ts.URL + "/none.jar", sum(good), size, 1 << 20, ErrUnavailable},
	}
	for name, r := range refused {
		if _, err := c.Download(ctx, r.url, dir, r.sum, r.size, r.max); !errors.Is(err, r.want) {
			t.Errorf("%s: %v, want %v", name, err, r.want)
		}
	}
	if n := files(); n != 0 {
		t.Fatalf("refused downloads left %d files", n)
	}

	path, err := c.Download(ctx, ts.URL+"/good.jar", dir, sum(good), size, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if got, n, err := FileSum(path); err != nil || got != sum(good) || n != size || !strings.HasSuffix(path, sum(good)+".jar") {
		t.Fatalf("stored file: %s %d %v at %s", got, n, err, path)
	}
	// A second call reuses the stored file.
	before := hits
	if _, err := c.Download(ctx, ts.URL+"/good.jar", dir, sum(good), size, 1<<20); err != nil || hits != before {
		t.Fatalf("second download: %v, %d new requests", err, hits-before)
	}
	// A stored file that was changed is fetched again.
	if err := os.WriteFile(path, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Download(ctx, ts.URL+"/good.jar", dir, sum(good), size, 1<<20); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := FileSum(path); got != sum(good) || files() != 1 {
		t.Fatalf("after a changed file: sum ok %v, %d files", got == sum(good), files())
	}
}
