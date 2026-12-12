// Package auth holds password hashing and the sign-in throttle.
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Password length limits, in characters. The byte cap bounds the work a
// sign-in request can ask for before the password is even checked.
const (
	PasswordMinChars = 10
	PasswordMaxChars = 128
	passwordMaxBytes = 4 * PasswordMaxChars
)

// ErrWeakPassword is the refusal for a password outside the length limits.
var ErrWeakPassword = fmt.Errorf("a password is %d to %d characters", PasswordMinChars, PasswordMaxChars)

// CheckPassword reports whether pw is acceptable as a new password.
func CheckPassword(pw string) error {
	if !utf8.ValidString(pw) || len(pw) > passwordMaxBytes {
		return ErrWeakPassword
	}
	if n := utf8.RuneCountInString(pw); n < PasswordMinChars || n > PasswordMaxChars {
		return ErrWeakPassword
	}
	return nil
}

// Params is the Argon2id cost of a new hash. A stored hash carries its own
// parameters, so changing these affects only passwords set afterwards.
type Params struct {
	Time      uint32 // passes
	MemoryKiB uint32
	Threads   uint8
}

// DefaultParams is RFC 9106's second recommended option: 64 MiB, 3 passes.
var DefaultParams = Params{Time: 3, MemoryKiB: 64 * 1024, Threads: 4}

const (
	argonSaltLen = 16
	argonKeyLen  = 32
)

// hashSlots bounds concurrent Argon2 runs: each takes 64 MiB, and sign-in is
// reachable without an account.
var hashSlots = make(chan struct{}, 2)

func idKey(pw string, salt []byte, time, memory uint32, threads uint8, keyLen uint32) []byte {
	hashSlots <- struct{}{}
	defer func() { <-hashSlots }()
	return argon2.IDKey([]byte(pw), salt, time, memory, threads, keyLen)
}

// HashPassword returns an encoded Argon2id hash of pw at DefaultParams.
func HashPassword(pw string) (string, error) { return DefaultParams.Hash(pw) }

// Hash returns an encoded Argon2id hash of pw at cost p. It refuses a
// password outside the length limits.
func (p Params) Hash(pw string) (string, error) {
	if err := CheckPassword(pw); err != nil {
		return "", err
	}
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := idKey(pw, salt, p.Time, p.MemoryKiB, p.Threads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, p.MemoryKiB, p.Time, p.Threads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

var errBadHash = errors.New("malformed password hash")

// VerifyPassword reports whether pw matches the encoded hash. A malformed
// hash is an error, never a match.
func VerifyPassword(encoded, pw string) (bool, error) {
	if len(pw) > passwordMaxBytes {
		return false, nil
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return false, errBadHash
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false, errBadHash
	}
	var memory, time uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &time, &threads); err != nil {
		return false, errBadHash
	}
	// Bound the work a stored hash can ask for: these come from our own
	// database, but a corrupt row must not hang or exhaust the host.
	if memory < 8*1024 || memory > 1024*1024 || time < 1 || time > 10 || threads < 1 || threads > 16 {
		return false, errBadHash
	}
	salt, err := base64.RawStdEncoding.Strict().DecodeString(parts[4])
	if err != nil || len(salt) < 8 || len(salt) > 64 {
		return false, errBadHash
	}
	want, err := base64.RawStdEncoding.Strict().DecodeString(parts[5])
	if err != nil || len(want) < 16 || len(want) > 64 {
		return false, errBadHash
	}
	got := idKey(pw, salt, time, memory, threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// Decoy returns a hash that matches no password a person can type. Verify
// against it when a sign-in names no account, so that request costs the
// same as one for a real account.
func (p Params) Decoy() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return p.Hash(base64.RawStdEncoding.EncodeToString(b))
}
