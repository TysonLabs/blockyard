// Package fabricmeta asks Fabric which mod loader version is current. A
// modpack file for a Fabric server names a loader version, so a launcher
// knows which one to install.
package fabricmeta

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sync"
	"time"
)

// URL is the only address this package talks to.
const URL = "https://meta.fabricmc.net/v2/versions/loader"

// ErrDown means Fabric's list could not be read.
var ErrDown = errors.New("the list of Fabric loader versions could not be fetched right now")

var versionRE = regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,3}){1,3}$`)

// Client reads and remembers the current loader version.
type Client struct {
	url string
	hc  *http.Client
	now func() time.Time

	mu      sync.Mutex
	version string
	fetched time.Time
}

// New returns a client.
func New() *Client {
	return &Client{url: URL, now: time.Now, hc: &http.Client{
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// LatestLoader returns the newest stable Fabric loader version. It asks
// Fabric at most every few hours; when Fabric does not answer, the last
// answer is used.
func (c *Client) LatestLoader(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.version != "" && c.now().Sub(c.fetched) < 6*time.Hour {
		return c.version, nil
	}
	v, err := c.fetch(ctx)
	if err != nil {
		if c.version != "" {
			return c.version, nil
		}
		return "", err
	}
	c.version, c.fetched = v, c.now()
	return v, nil
}

func (c *Client) fetch(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "blockyard")
	resp, err := c.hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrDown, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: status %d", ErrDown, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrDown, err)
	}
	var list []struct {
		Version string `json:"version"`
		Stable  bool   `json:"stable"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return "", fmt.Errorf("%w: %v", ErrDown, err)
	}
	// The list is newest first.
	for _, l := range list {
		if l.Stable && versionRE.MatchString(l.Version) {
			return l.Version, nil
		}
	}
	return "", fmt.Errorf("%w: no stable version in the list", ErrDown)
}
