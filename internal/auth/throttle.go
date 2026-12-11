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
	count   int
	pending int
	start   time.Time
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
// checked now and, when it may, reserves one attempt in each bucket. The
// reservation prevents concurrent requests from all passing the check before
// any of their password hashes finish. The caller must finish an allowed
// attempt with Fail, Succeed or Cancel. account must be a normalised username
// (bounded length); callers pass a fixed placeholder for a name that fails
// the grammar.
func (t *Throttle) Allow(account, addr string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	pair, acct, ad := keys(account, addr)
	ks := []string{pair, acct, ad}
	limits := []int{throttlePairMax, throttleAccountMax, throttleAddrMax}
	bs := make([]*bucket, len(ks))
	missing := 0
	for i, k := range ks {
		bs[i] = t.live(k, now)
		if bs[i] == nil {
			missing++
			continue
		}
		if bs[i].count+bs[i].pending >= limits[i] {
			return false
		}
	}
	// With the table full and nothing expired, an attempt whose three
	// dimensions cannot all be counted is not allowed.
	if len(t.buckets)+missing > throttleMaxKeys {
		t.sweep(now)
		missing = 0
		for i, k := range ks {
			bs[i] = t.live(k, now)
			if bs[i] == nil {
				missing++
			}
		}
		if len(t.buckets)+missing > throttleMaxKeys {
			return false
		}
	}
	for i, k := range ks {
		if bs[i] == nil {
			bs[i] = &bucket{start: now}
			t.buckets[k] = bs[i]
		}
		bs[i].pending++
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
		if b.pending > 0 {
			b.pending--
		}
		b.count++
		if b.count == limits[k] {
			locked = true
		}
	}
	return locked
}

// Succeed completes one reserved attempt and clears prior failures for the
// account+address pair. The per-account and per-address failure counts stay:
// a correct password from one device does not reset guesses made elsewhere.
func (t *Throttle) Succeed(account, addr string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	pair, acct, ad := keys(account, addr)
	if b := t.live(pair, now); b != nil {
		if b.pending > 0 {
			b.pending--
		}
		b.count = 0
		if b.pending == 0 {
			delete(t.buckets, pair)
		}
	}
	for _, k := range []string{acct, ad} {
		if b := t.live(k, now); b != nil {
			if b.pending > 0 {
				b.pending--
			}
			if b.count == 0 && b.pending == 0 {
				delete(t.buckets, k)
			}
		}
	}
}

// Cancel releases one reserved attempt without changing any failure count.
// It is used when the database fails before authentication can finish.
func (t *Throttle) Cancel(account, addr string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	pair, acct, ad := keys(account, addr)
	for _, k := range []string{pair, acct, ad} {
		if b := t.live(k, now); b != nil {
			if b.pending > 0 {
				b.pending--
			}
			if b.count == 0 && b.pending == 0 {
				delete(t.buckets, k)
			}
		}
	}
}

func (t *Throttle) sweep(now time.Time) {
	for k, b := range t.buckets {
		if now.Sub(b.start) >= throttleWindow {
			delete(t.buckets, k)
		}
	}
}
