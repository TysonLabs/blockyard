package fabricmeta

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestLatestLoader(t *testing.T) {
	ctx := context.Background()
	var body atomic.Value
	var hits atomic.Int64
	body.Store(`[{"version":"0.21.0-beta.1","stable":false},{"version":"<script>","stable":true},{"version":"0.20.1","stable":true},{"version":"0.20.0","stable":true}]`)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		s := body.Load().(string)
		if s == "" {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		w.Write([]byte(s))
	}))
	defer ts.Close()
	c := New()
	c.url = ts.URL
	now := time.Unix(1_800_000_000, 0)
	c.now = func() time.Time { return now }

	if v, err := c.LatestLoader(ctx); err != nil || v != "0.20.1" {
		t.Fatalf("loader = %q, %v", v, err)
	}
	if v, _ := c.LatestLoader(ctx); v != "0.20.1" || hits.Load() != 1 {
		t.Fatalf("the answer was not remembered: %d requests", hits.Load())
	}
	// Later, Fabric is down: the last answer stands.
	now = now.Add(7 * time.Hour)
	body.Store("")
	if v, err := c.LatestLoader(ctx); err != nil || v != "0.20.1" {
		t.Fatalf("while down: %q, %v", v, err)
	}
	body.Store(`[{"version":"0.20.2","stable":true}]`)
	if v, _ := c.LatestLoader(ctx); v != "0.20.2" {
		t.Fatalf("new answer = %q", v)
	}

	// Nothing remembered and nothing usable: an error, never a made-up version.
	for _, bad := range []string{"", "not json", "[]", `[{"version":"1.0.0","stable":false}]`, `[{"version":"../../x","stable":true}]`} {
		body.Store(bad)
		fresh := New()
		fresh.url = ts.URL
		if v, err := fresh.LatestLoader(ctx); !errors.Is(err, ErrDown) || v != "" {
			t.Errorf("body %q: %q, %v", bad, v, err)
		}
	}
}
