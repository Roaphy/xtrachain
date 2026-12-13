// Package passwd stores the web UI login as a PBKDF2-HMAC-SHA256 hash.
//
// The UI can restore over a live datadir, so its password is not kept in the
// config and not kept in clear in the state directory either: one JSON record
// holds the user, a random salt and the hash, mode 0600.
//
// A fresh install starts as admin/admin and the record is flagged, so the UI
// refuses everything but the change form until a real password is set.
package passwd

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	Algorithm       = "pbkdf2-sha256"
	Iterations      = 120000
	MinLength       = 12
	MinClasses      = 4
	DefaultUser     = "admin"
	DefaultPassword = "admin"
	FileName        = "ui-passwd.json"
)

// Record is the on-disk login record.
type Record struct {
	User       string `json:"user"`
	Algo       string `json:"algo"`
	Iterations int    `json:"iterations"`
	Salt       string `json:"salt"`
	Hash       string `json:"hash"`
	MustChange bool   `json:"must_change"`
	UpdatedAt  string `json:"updated_at"`
}

// Path is the record's file inside a state directory.
func Path(dir string) string {
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, FileName)
}

// Load reads the record, or nil when there is none or it is not usable.
func Load(file string) *Record {
	if file == "" || !isFile(file) {
		return nil
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var record Record
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil
	}
	if record.User == "" || record.Salt == "" || record.Hash == "" {
		return nil
	}
	return &record
}

// Save writes the record 0600, through a temporary file, so a crash cannot
// leave half a record behind.
func Save(file string, record *Record) error {
	if file == "" {
		return errors.New("no password file path given")
	}
	if record == nil {
		return errors.New("no record to save")
	}

	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return fmt.Errorf("cannot write %s: %w", file, err)
	}

	tmp := fmt.Sprintf("%s.tmp.%d", file, os.Getpid())
	body, err := marshal(record)
	if err != nil {
		return err
	}
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return fmt.Errorf("cannot write %s: %w", tmp, err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("cannot write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, file); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("cannot replace %s: %w", file, err)
	}
	_ = os.Chmod(file, 0o600)
	return nil
}

// NewRecord hashes $password for $user.
func NewRecord(user, password string, mustChange bool) (*Record, error) {
	if user == "" {
		user = DefaultUser
	}

	salt, err := randomBytes(16)
	if err != nil {
		return nil, err
	}
	hash := pbkdf2([]byte(password), salt, Iterations, 32)

	return &Record{
		User:       user,
		Algo:       Algorithm,
		Iterations: Iterations,
		Salt:       base64.StdEncoding.EncodeToString(salt),
		Hash:       base64.StdEncoding.EncodeToString(hash),
		MustChange: mustChange,
		UpdatedAt:  time.Now().Format("2006-01-02 15:04:05"),
	}, nil
}

// DefaultRecord is what a first start writes: admin/admin, flagged for a change.
func DefaultRecord(user string) (*Record, error) {
	return NewRecord(user, DefaultPassword, true)
}

// Ensure returns the record on disk, creating admin/admin when there is none.
func Ensure(file, user string) (*Record, error) {
	if record := Load(file); record != nil {
		return record, nil
	}
	record, err := DefaultRecord(user)
	if err != nil {
		return nil, err
	}
	if err := Save(file, record); err != nil {
		return nil, err
	}
	return record, nil
}

// SetPassword replaces the password and clears the change flag.
func SetPassword(file, user, password string) (*Record, error) {
	record, err := NewRecord(user, password, false)
	if err != nil {
		return nil, err
	}
	if err := Save(file, record); err != nil {
		return nil, err
	}
	return record, nil
}

// Problem is a reason to refuse a new password, or "" when it is acceptable.
// The rule follows the NCA Secure Coding Standard (Table A, A7-28 and A7-29):
// four character kinds, no run of three equal characters, no simple sequence,
// not the user name and not a common password.
func Problem(user, password string) string {
	switch {
	case password == "":
		return "the password is empty"
	case password == DefaultPassword:
		return "the default password cannot be kept: choose another one"
	case strings.ContainsAny(password, "\r\n"):
		return "the password must not contain a line break"
	case len(password) < MinLength:
		return fmt.Sprintf("the password must be at least %d characters", MinLength)
	case len(password) > 1024:
		return "the password must be 1024 bytes or fewer"
	case classes(password) < MinClasses:
		return "the password must include upper case, lower case, a digit and a symbol"
	case hasRun(password, 3):
		return "the password must not repeat the same character three times in a row"
	case hasSequence(password, 3):
		return "the password must not contain a sequence like abc or 123"
	case user != "" && strings.Contains(strings.ToLower(password), strings.ToLower(user)):
		return "the password must not contain the user name"
	case isCommonPassword(password):
		return "the password is too common: choose another one"
	}
	return ""
}

// Verify checks a user and password pair against a record.
func Verify(record *Record, user, password string) bool {
	if record == nil {
		return false
	}

	userOK := same(user, record.User)

	salt, err := base64.StdEncoding.DecodeString(record.Salt)
	if err != nil || len(salt) == 0 {
		return false
	}
	want, err := base64.StdEncoding.DecodeString(record.Hash)
	if err != nil || len(want) == 0 {
		return false
	}

	rounds := record.Iterations
	if rounds <= 0 {
		rounds = Iterations
	}
	if rounds < 1000 { // a tampered file cannot hang us
		rounds = 1000
	}
	if rounds > 1000000 {
		rounds = 1000000
	}

	got := pbkdf2([]byte(password), salt, rounds, len(want))
	return userOK && subtle.ConstantTimeCompare(got, want) == 1
}

// classes counts the kinds of character a password uses.
func classes(password string) int {
	var lower, upper, digit, other bool
	for i := 0; i < len(password); i++ {
		char := password[i]
		switch {
		case char >= 'a' && char <= 'z':
			lower = true
		case char >= 'A' && char <= 'Z':
			upper = true
		case char >= '0' && char <= '9':
			digit = true
		default:
			other = true
		}
	}
	count := 0
	for _, used := range []bool{lower, upper, digit, other} {
		if used {
			count++
		}
	}
	return count
}

// commonPasswords are the obvious choices the NCA Secure Coding Standard names
// (A7-28). The list is short on purpose: it is a floor, not a dictionary.
var commonPasswords = map[string]bool{
	"password": true, "passw0rd": true, "p@ssw0rd": true, "secret123": true,
	"admin": true, "administrator": true, "qwerty": true, "letmein": true,
	"welcome": true, "changeme": true, "iloveyou": true, "monkey": true,
	"dragon": true, "football": true, "baseball": true, "sunshine": true,
	"princess": true, "shadow": true, "master": true, "xtrachain": true,
}

// isCommonPassword reports a listed word, alone or inside a longer password.
func isCommonPassword(password string) bool {
	lower := strings.ToLower(password)
	if commonPasswords[lower] {
		return true
	}
	for word := range commonPasswords {
		if len(word) >= 6 && strings.Contains(lower, word) {
			return true
		}
	}
	return false
}

// hasRun reports n or more equal characters in a row.
func hasRun(password string, n int) bool {
	run := 1
	for i := 1; i < len(password); i++ {
		if password[i] == password[i-1] {
			run++
			if run >= n {
				return true
			}
		} else {
			run = 1
		}
	}
	return false
}

// hasSequence reports n or more consecutive characters in order, as in "abc"
// or "321".
func hasSequence(password string, n int) bool {
	lower := strings.ToLower(password)
	up, down := 1, 1
	for i := 1; i < len(lower); i++ {
		switch int(lower[i]) - int(lower[i-1]) {
		case 1:
			up++
			down = 1
		case -1:
			down++
			up = 1
		default:
			up, down = 1, 1
		}
		if up >= n || down >= n {
			return true
		}
	}
	return false
}

// pbkdf2 derives the login hash exactly as the Perl version did.
//
// It is not textbook PBKDF2: Perl calls Digest::SHA::hmac_sha256($data, $key),
// so the first round keys the HMAC with salt||password over the block counter.
// That is the scheme every existing ui-passwd.json was written with, so a port
// that switched to RFC 8018 would lock every operator out of their own UI. A
// record made by either version therefore verifies in the other.
func pbkdf2(password, salt []byte, rounds, length int) []byte {
	if length <= 0 {
		length = 32
	}

	firstKey := make([]byte, 0, len(salt)+len(password))
	firstKey = append(firstKey, salt...)
	firstKey = append(firstKey, password...)

	out := make([]byte, 0, length)
	for block := uint32(1); len(out) < length; block++ {
		mac := hmac.New(sha256.New, firstKey)
		mac.Write([]byte{byte(block >> 24), byte(block >> 16), byte(block >> 8), byte(block)})
		u := mac.Sum(nil)

		t := make([]byte, len(u))
		copy(t, u)
		for round := 2; round <= rounds; round++ {
			mac = hmac.New(sha256.New, password)
			mac.Write(u)
			u = mac.Sum(nil)
			for i := range t {
				t[i] ^= u[i]
			}
		}
		out = append(out, t...)
	}
	return out[:length]
}

func randomBytes(count int) ([]byte, error) {
	buf := make([]byte, count)
	if _, err := rand.Read(buf); err != nil {
		return nil, fmt.Errorf("cannot read random bytes: %w", err)
	}
	return buf, nil
}

// same compares without leaking where the first difference is.
func same(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func marshal(record *Record) ([]byte, error) {
	body, err := json.MarshalIndent(record, "", "   ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
