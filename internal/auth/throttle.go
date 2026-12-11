package auth

import (
	"sync"
	"time"
)

// Sign-in throttle limits. The person most likely to guess a parent's
// password shares the house and the network, so guesses are bounded two
// ways: per account and address (a quick lock that the real owner, on
// another device, does not feel), and per account over all addresses (a
// slower cap that changing address does not reset).
const (
	throttleWindow     = 15 * time.Minute
	throttlePairMax    = 5    // failures per account+address per window
	throttleAccountMax = 30   // failures per account, any address, per window
	throttleAddrMax    = 60   // failures per address, any account, per window
	throttleMaxKeys    = 4096 // tracked keys; at the cap the throttle refuses new keys
)

type bucket struct {
	count int
	start time.Time
}

// Throttle counts failed sign-ins in memory. The zero value is not usable;
// call NewThrottle.
type Throttle struct {
	mu      sync.Mutex
	now     func() time.Time
	buckets map[string]*bucket
}

// NewThrottle returns an empty throttle. now is the clock (time.Now).
func NewThrottle(now func() time.Time) *Throttle {
	return &Throttle{now: now, buckets: map[string]*bucket{}}
}

func keys(account, addr string) (pair, acct, ad string) {
	return "p\x00" + account + "\x00" + addr, "a\x00" + account, "i\x00" + addr
}

// live returns the bucket for key if its window is still open.
func (t *Throttle) live(key string, now time.Time) *bucket {
	b := t.buckets[key]
	if b == nil {
		return nil
	}
	if now.Sub(b.start) >= throttleWindow {
		delete(t.buckets, key)
		return nil
	}
	return b
}

// Allow reports whether a sign-in attempt for account from addr may be
// checked now. account must be a normalised username (bounded length);
// callers pass a fixed placeholder for a name that fails the grammar.
func (t *Throttle) Allow(account, addr string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	pair, acct, ad := keys(account, addr)
	if b := t.live(pair, now); b != nil && b.count >= throttlePairMax {
		return false
	}
	if b := t.live(acct, now); b != nil && b.count >= throttleAccountMax {
		return false
	}
	if b := t.live(ad, now); b != nil && b.count >= throttleAddrMax {
		return false
	}
	// With the table full and nothing expired, an untracked key cannot be
	// counted. Refuse it: an attempt that cannot be counted is not allowed.
	if len(t.buckets) >= throttleMaxKeys {
		t.sweep(now)
		if len(t.buckets) >= throttleMaxKeys {
			return t.buckets[pair] != nil
		}
	}
	return true
}

// Fail records a failed attempt. It reports whether this failure reached a
// limit, so the caller can record the lock once, when it starts.
func (t *Throttle) Fail(account, addr string) (locked bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	pair, acct, ad := keys(account, addr)
	limits := map[string]int{pair: throttlePairMax, acct: throttleAccountMax, ad: throttleAddrMax}
	for _, k := range []string{pair, acct, ad} {
		b := t.live(k, now)
		if b == nil {
			if len(t.buckets) >= throttleMaxKeys {
				t.sweep(now)
				if len(t.buckets) >= throttleMaxKeys {
					continue
				}
			}
			b = &bucket{start: now}
			t.buckets[k] = b
		}
		b.count++
		if b.count == limits[k] {
			locked = true
		}
	}
	return locked
}

// Succeed clears the account+address pair after a good sign-in. The
// per-account and per-address counts stay: a correct password from one
// device does not reset the guesses made elsewhere.
func (t *Throttle) Succeed(account, addr string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	pair, _, _ := keys(account, addr)
	delete(t.buckets, pair)
}

func (t *Throttle) sweep(now time.Time) {
	for k, b := range t.buckets {
		if now.Sub(b.start) >= throttleWindow {
			delete(t.buckets, k)
		}
	}
}
