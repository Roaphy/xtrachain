package crypto

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

var haveAge *bool

// AgeAvailable reports whether the age binary is in PATH. age wraps the
// per-backup key with a public key, so the host never holds the key that can
// read it.
func AgeAvailable() bool {
	if haveAge != nil {
		return *haveAge
	}
	_, err := exec.LookPath("age")
	ok := err == nil
	haveAge = &ok
	return ok
}

func ageRun(args ...string) error {
	cmd := exec.Command("age", args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		message := strings.TrimSpace(string(output))
		if message == "" {
			message = err.Error()
		}
		return errors.New(message)
	}
	return nil
}

// AgeEncryptFile encrypts in to out for one age recipient. The output is
// written to a temporary name and renamed, so a failure leaves no partial file.
func AgeEncryptFile(recipient, in, out string) error {
	if !AgeAvailable() {
		return errors.New("age is required to wrap a backup key (install the age package)")
	}
	recipient = strings.TrimSpace(recipient)
	if recipient == "" {
		return errors.New("no age recipient is set")
	}
	if !isFile(in) {
		return fmt.Errorf("the key to wrap %s does not exist", in)
	}

	tmp := out + ".tmp"
	_ = os.Remove(tmp)
	if err := ageRun("-r", recipient, "-o", tmp, in); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("age could not wrap the backup key: %w", err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, out); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("cannot replace %s: %w", out, err)
	}
	return nil
}

// AgeDecryptFile decrypts in with the private identity to out.
func AgeDecryptFile(identity, in, out string) error {
	if !AgeAvailable() {
		return errors.New("age is required to unwrap a backup key (install the age package)")
	}
	identity = strings.TrimSpace(identity)
	if identity == "" {
		return errors.New("no age identity is set")
	}
	if !isFile(identity) {
		return fmt.Errorf("the age identity file %s is not readable", identity)
	}
	if !isFile(in) {
		return fmt.Errorf("the wrapped key %s is not readable", in)
	}

	tmp := out + ".tmp"
	_ = os.Remove(tmp)
	if err := ageRun("-d", "-i", identity, "-o", tmp, in); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("age could not unwrap the backup key: %w", err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, out); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("cannot replace %s: %w", out, err)
	}
	return nil
}
