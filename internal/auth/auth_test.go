package auth

import (
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// cheap keeps the tests fast. It is the lowest memory VerifyPassword accepts.
var cheap = Params{Time: 1, MemoryKiB: 8 * 1024, Threads: 1}

func TestPassword_RoundTrip(t *testing.T) {
	const pw = "correct horse battery"
	h, err := cheap.Hash(pw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=8192,t=1,p=1$") {
		t.Fatalf("unexpected encoding: %s", h)
	}
	if ok, err := VerifyPassword(h, pw); err != nil || !ok {
		t.Fatalf("right password refused: %v %v", ok, err)
	}
	for _, wrong := range []string{"correct horse batterx", "", pw + " ", strings.Repeat("x", 5000)} {
		if ok, err := VerifyPassword(h, wrong); err != nil || ok {
			t.Errorf("wrong password %q: ok=%v err=%v", wrong[:min(len(wrong), 12)], ok, err)
		}
	}
	// Two hashes of one password differ (random salt).
	h2, _ := cheap.Hash(pw)
	if h == h2 {
		t.Error("two hashes of the same password are equal")
	}
}

func TestPassword_Policy(t *testing.T) {
	cases := []struct {
		pw string
		ok bool
	}{
		{strings.Repeat("a", 9), false},
		{strings.Repeat("a", 10), true},
		{strings.Repeat("é", 10), true}, // 10 characters, 20 bytes
		{strings.Repeat("a", 128), true},
		{strings.Repeat("é", 128), true},
		{strings.Repeat("a", 129), false},
		{"abcdefghi\xff", false}, // not UTF-8
		{"", false},
	}
	for _, c := range cases {
		err := CheckPassword(c.pw)
		if (err == nil) != c.ok {
			t.Errorf("CheckPassword(%d bytes): err=%v, want ok=%v", len(c.pw), err, c.ok)
		}
		if _, herr := cheap.Hash(c.pw); (herr == nil) != c.ok {
			t.Errorf("Hash(%d bytes): err=%v, want ok=%v", len(c.pw), herr, c.ok)
		}
		if err != nil && !errors.Is(err, ErrWeakPassword) {
			t.Errorf("refusal is not ErrWeakPassword: %v", err)
		}
	}
}

func TestVerifyPassword_MalformedHashIsAnErrorNotAMatch(t *testing.T) {
	good, _ := cheap.Hash("correct horse battery")
	parts := strings.Split(good, "$")
	mutate := func(i int, v string) string {
		p := append([]string(nil), parts...)
		p[i] = v
		return strings.Join(p, "$")
	}
	bad := []string{
		"",
		"plaintext",
		"$argon2id$test",
		mutate(1, "argon2i"),
		mutate(2, "v=18"),
		mutate(3, "m=4,t=1,p=1"),        // below the memory floor
		mutate(3, "m=99999999,t=1,p=1"), // would allocate ~95 GiB
		mutate(3, "m=8192,t=9999,p=1"),  // would run for minutes
		mutate(3, "m=8192,t=1,p=0"),     // zero threads
		mutate(4, "!!!"),                // salt is not base64
		mutate(5, ""),                   // empty key
		mutate(5, "AAAA"),               // 3-byte key
		good + "$extra",
	}
	for _, h := range bad {
		ok, err := VerifyPassword(h, "correct horse battery")
		if ok || err == nil {
			t.Errorf("hash %q: ok=%v err=%v, want an error", h, ok, err)
		}
	}
}

func TestDecoy_MatchesNothingTyped(t *testing.T) {
	d, err := cheap.Decoy()
	if err != nil {
		t.Fatal(err)
	}
	for _, pw := range []string{"", "password123", "blockyard-decoy-password"} {
		if ok, err := VerifyPassword(d, pw); ok || err != nil {
			t.Errorf("decoy matched %q (err %v)", pw, err)
		}
	}
	d2, _ := cheap.Decoy()
	if d == d2 {
		t.Error("two decoys are equal")
	}
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func TestThrottle_PairLockAndWindow(t *testing.T) {
	c := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	th := NewThrottle(c.now)

	for i := 1; i <= throttlePairMax; i++ {
		if !th.Allow("dana", "10.0.0.5") {
			t.Fatalf("attempt %d refused before the limit", i)
		}
		locked := th.Fail("dana", "10.0.0.5")
		if locked != (i == throttlePairMax) {
			t.Fatalf("failure %d: locked=%v", i, locked)
		}
	}
	if th.Allow("dana", "10.0.0.5") {
		t.Fatal("attempt allowed after the pair limit")
	}
	// The real owner on another device is not locked out by it.
	if !th.Allow("dana", "10.0.0.9") {
		t.Fatal("another address was locked out by one address's failures")
	}
	// Another account from the locked address is still allowed.
	if !th.Allow("sam", "10.0.0.5") {
		t.Fatal("another account was locked out")
	}

	c.t = c.t.Add(throttleWindow - time.Second)
	if th.Allow("dana", "10.0.0.5") {
		t.Fatal("lock ended before the window")
	}
	c.t = c.t.Add(time.Second)
	if !th.Allow("dana", "10.0.0.5") {
		t.Fatal("lock outlived the window")
	}
}

func TestThrottle_InFlightAttemptsAreBounded(t *testing.T) {
	c := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	th := NewThrottle(c.now)

	// Password checks finish after Allow. Hold every allowed attempt in
	// flight at once, as parallel HTTP requests do while waiting for Argon2.
	const requests = 40
	start := make(chan struct{})
	var wg sync.WaitGroup
	var allowed atomic.Int32
	for range requests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if th.Allow("dana", "10.0.0.5") {
				allowed.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := int(allowed.Load()); got != throttlePairMax {
		t.Fatalf("%d concurrent password checks allowed, want %d", got, throttlePairMax)
	}
	for range throttlePairMax {
		th.Fail("dana", "10.0.0.5")
	}
	if th.Allow("dana", "10.0.0.5") {
		t.Fatal("attempt allowed after the in-flight failures completed")
	}
}

func TestThrottle_AccountCapSurvivesAddressChanges(t *testing.T) {
	c := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	th := NewThrottle(c.now)

	// One guess per address never trips the pair limit; the account cap must.
	n := 0
	for ; n < throttleAccountMax+10; n++ {
		addr := "10.0.1." + strconv.Itoa(n)
		if !th.Allow("dana", addr) {
			break
		}
		th.Fail("dana", addr)
	}
	if n != throttleAccountMax {
		t.Fatalf("account allowed %d guesses across addresses, want %d", n, throttleAccountMax)
	}
	// A correct password does not reset the account-wide count.
	th.Succeed("dana", "10.0.9.9")
	if th.Allow("dana", "10.0.9.9") {
		t.Fatal("a success elsewhere reset the account-wide count")
	}
}

func TestThrottle_SucceedClearsOnlyThePair(t *testing.T) {
	c := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	th := NewThrottle(c.now)
	for range throttlePairMax - 1 {
		th.Fail("dana", "10.0.0.5")
	}
	th.Succeed("dana", "10.0.0.5")
	for i := range throttlePairMax {
		if !th.Allow("dana", "10.0.0.5") {
			t.Fatalf("attempt %d refused: the pair count was not cleared", i+1)
		}
		th.Fail("dana", "10.0.0.5")
	}
	if th.Allow("dana", "10.0.0.5") {
		t.Fatal("pair limit not enforced after a clear")
	}
}

func TestThrottle_AddressCapAcrossAccounts(t *testing.T) {
	c := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	th := NewThrottle(c.now)
	n := 0
	for ; n < throttleAddrMax+10; n++ {
		acct := "user" + strconv.Itoa(n)
		if !th.Allow(acct, "10.0.0.5") {
			break
		}
		th.Fail(acct, "10.0.0.5")
	}
	if n != throttleAddrMax {
		t.Fatalf("address allowed %d guesses across accounts, want %d", n, throttleAddrMax)
	}
}

func TestThrottle_FullTableRefusesUncountableAttempts(t *testing.T) {
	c := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	th := NewThrottle(c.now)
	for i := 0; len(th.buckets) < throttleMaxKeys; i++ {
		th.Fail("user"+strconv.Itoa(i), "10."+strconv.Itoa(i/250)+".0."+strconv.Itoa(i%250))
	}
	if len(th.buckets) > throttleMaxKeys {
		t.Fatalf("table grew to %d keys, cap is %d", len(th.buckets), throttleMaxKeys)
	}
	if th.Allow("fresh", "192.168.9.9") {
		t.Fatal("an attempt that cannot be counted was allowed")
	}
	th.Fail("fresh", "192.168.9.9")
	if len(th.buckets) > throttleMaxKeys {
		t.Fatalf("Fail grew the table past its cap: %d", len(th.buckets))
	}
	// When the window passes the table empties and attempts are allowed.
	c.t = c.t.Add(throttleWindow)
	if !th.Allow("fresh", "192.168.9.9") {
		t.Fatal("still refusing after every bucket expired")
	}
}
