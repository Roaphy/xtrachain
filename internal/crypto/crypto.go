// Package crypto stores the MySQL password encrypted at rest.
//
// It keeps the exact scheme the Perl version used so an existing xtrachain.key
// and password_enc keep working across the port: openssl enc -aes-256-cbc
// -pbkdf2 -iter 200000 -salt -base64 -A, with the key handed over in an
// environment variable and never in argv. Go has its own ciphers, but a port
// that changed the format would lock people out of their own config.
package crypto

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

var opts = []string{"-aes-256-cbc", "-pbkdf2", "-iter", "200000", "-salt", "-base64", "-A"}

var haveOpenSSL *bool

func Available() bool {
	if haveOpenSSL != nil {
		return *haveOpenSSL
	}
	cmd := exec.Command("openssl", "version")
	cmd.Stdout = nil
	cmd.Stderr = nil
	ok := cmd.Run() == nil
	haveOpenSSL = &ok
	return ok
}

func RandomBytes(count int) ([]byte, error) {
	if count <= 0 {
		count = 32
	}
	buf := make([]byte, count)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// RandomToken is a URL-safe login token: 32 random bytes, unpadded base64.
func RandomToken(count int) (string, error) {
	buf, err := RandomBytes(count)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// EnsureKey creates the key file on first use: 32 random bytes, base64, 0600.
func EnsureKey(file string) error {
	if file == "" {
		return errors.New("no key file path given")
	}
	if isFile(file) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}

	buf, err := RandomBytes(32)
	if err != nil {
		return err
	}

	fh, err := os.OpenFile(file, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("cannot write %s: %w", file, err)
	}
	if _, err := fh.WriteString(base64.StdEncoding.EncodeToString(buf) + "\n"); err != nil {
		_ = fh.Close()
		return err
	}
	if err := fh.Chmod(0o600); err != nil {
		_ = fh.Close()
		return err
	}
	if err := fh.Close(); err != nil {
		return fmt.Errorf("cannot close %s: %w", file, err)
	}
	return nil
}

func Encrypt(plain, keyfile string) (string, error) { return crypt(nil, plain, keyfile) }
func Decrypt(blob, keyfile string) (string, error)  { return crypt([]string{"-d"}, blob, keyfile) }

func readKey(file string) (string, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("cannot read the key file %s: %w", file, err)
	}
	key := strings.TrimRight(string(raw), " \t\r\n")
	if key == "" {
		return "", fmt.Errorf("the key file %s is empty", file)
	}
	return key, nil
}

func crypt(direction []string, input, keyfile string) (string, error) {
	if !Available() {
		return "", errors.New("openssl is required to store an encrypted password (not found in PATH)")
	}
	if err := EnsureKey(keyfile); err != nil {
		return "", err
	}
	key, err := readKey(keyfile)
	if err != nil {
		return "", err
	}

	name := fmt.Sprintf("XTRACHAIN_SECRET_%d_%d", os.Getpid(), randomInt(1_000_000))

	args := append([]string{"enc"}, direction...)
	args = append(args, opts...)
	args = append(args, "-pass", "env:"+name)

	cmd := exec.Command("openssl", args...)
	cmd.Env = append(os.Environ(), name+"="+key)
	cmd.Stdin = strings.NewReader(input)

	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut

	if err := cmd.Run(); err != nil {
		code := -1
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		}
		return "", fmt.Errorf("openssl could not process the password (exit %d); is the key file %s the one used to encrypt it?", code, keyfile)
	}

	return strings.TrimRight(out.String(), " \t\r\n"), nil
}

func randomInt(max int64) int64 {
	n, err := rand.Int(rand.Reader, big.NewInt(max))
	if err != nil {
		return 0
	}
	return n.Int64()
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
