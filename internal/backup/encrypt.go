package backup

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Roaphy/xtrachain/internal/config"
)

// mariadb-backup has no backup-level encryption (xtrabackup's --encrypt does
// not exist there). For a MariaDB backup, xtrachain encrypts the backup files
// itself, after mariadb-backup has finished and compressed them.
//
// Format: "XTCENC1\n" + 16-byte IV + ciphertext + 32-byte HMAC-SHA256 tag.
// The cipher is AES-CTR with the key from encrypt_key_file; the MAC key is
// derived from the same key. The checkpoints, info and manager.json files stay
// in clear, so xtrachain can list and check a chain before it decrypts it.

const (
	encMagic   = "XTCENC1\n"
	encIVSize  = 16
	encTagSize = 32
)

// backupPlainFiles are never encrypted, so chain checks still work on an
// encrypted backup.
var backupPlainFiles = map[string]bool{
	"manager.json":               true,
	"xtrabackup_checkpoints":     true,
	"mariadb_backup_checkpoints": true,
	"xtrabackup_info":            true,
	"mariadb_backup_info":        true,
}

func encryptKeyBytes(algorithm, keyFile string) ([]byte, error) {
	algorithm = strings.ToUpper(strings.TrimSpace(algorithm))
	want := 0
	switch algorithm {
	case "AES128":
		want = 16
	case "AES192":
		want = 24
	case "AES256":
		want = 32
	default:
		return nil, fmt.Errorf("unknown encryption algorithm %q", algorithm)
	}
	raw, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("cannot read the key file %s: %v", keyFile, err)
	}
	raw = []byte(strings.TrimRight(string(raw), "\r\n"))
	if len(raw) != want {
		return nil, fmt.Errorf("%s holds %d characters, but %s needs %d", keyFile, len(raw), algorithm, want)
	}
	return raw, nil
}

func deriveMACKey(key []byte) []byte {
	h := sha256.New()
	h.Write([]byte("xtrachain-backup-mac|"))
	h.Write(key)
	return h.Sum(nil)
}

// storedCompress is what manager.json records for a backup. MariaDB backups
// use QuickLZ whatever zstd or lz4 was asked for.
func storedCompress(cfg *config.Config, bin string) string {
	compress := cfg.Compress()
	if isMariaDBBin(bin) && compress != "" && compress != "none" {
		return "quicklz"
	}
	return compress
}

// encryptForMariaDB encrypts a MariaDB backup directory right after the tool
// finished, before Record hashes the files into the manifest.
func (b *Backup) encryptForMariaDB(dir, bin string) error {
	if !isMariaDBBin(bin) {
		return nil
	}
	algorithm := b.Config.Encrypt()
	if algorithm == "" || algorithm == "none" {
		return nil
	}
	if _, err := b.Config.StoreEncryptKey(); err != nil {
		return err
	}
	b.Log.Infof("encrypting backup files (%s)", algorithm)
	return encryptBackupFiles(dir, algorithm, b.Config.EncryptKeyFile())
}

// encryptBackupFiles encrypts every data file of a MariaDB backup directory.
func encryptBackupFiles(dir, algorithm, keyFile string) error {
	key, err := encryptKeyBytes(algorithm, keyFile)
	if err != nil {
		return err
	}
	return walkBackupFiles(dir, func(path string) error {
		return encryptOneFile(path, key)
	})
}

// decryptBackupFiles reverses encryptBackupFiles. Files without the magic
// header were already plain and are left alone.
func decryptBackupFiles(dir, algorithm, keyFile string) error {
	key, err := encryptKeyBytes(algorithm, keyFile)
	if err != nil {
		return err
	}
	return walkBackupFiles(dir, func(path string) error {
		return decryptOneFile(path, key)
	})
}

func walkBackupFiles(dir string, fn func(path string) error) error {
	return filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info == nil || info.IsDir() || !info.Mode().IsRegular() {
			return nil
		}
		rel, rerr := filepath.Rel(dir, path)
		if rerr != nil {
			return nil
		}
		if strings.HasPrefix(filepath.Base(rel), ".") {
			return nil
		}
		if backupPlainFiles[filepath.ToSlash(rel)] {
			return nil
		}
		if err := fn(path); err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		return nil
	})
}

func encryptOneFile(path string, key []byte) error {
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	info, err := src.Stat()
	if err != nil {
		src.Close()
		return err
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		src.Close()
		return err
	}
	iv := make([]byte, encIVSize)
	if _, randErr := rand.Read(iv); randErr != nil {
		src.Close()
		return randErr
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), ".xtcenc-*")
	if err != nil {
		src.Close()
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		tmp.Close()
		_ = os.Remove(tmpName)
	}

	mac := hmac.New(sha256.New, deriveMACKey(key))
	header := append([]byte(encMagic), iv...)
	if _, err := tmp.Write(header); err != nil {
		src.Close()
		cleanup()
		return err
	}
	mac.Write(header)

	stream := cipher.NewCTR(block, iv)
	buf := make([]byte, 128*1024)
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			out := make([]byte, n)
			stream.XORKeyStream(out, buf[:n])
			if _, werr := tmp.Write(out); werr != nil {
				src.Close()
				cleanup()
				return werr
			}
			mac.Write(out)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			src.Close()
			cleanup()
			return rerr
		}
	}
	src.Close()

	if _, err := tmp.Write(mac.Sum(nil)); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	return os.Rename(tmpName, path)
}

func decryptOneFile(path string, key []byte) error {
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	info, err := src.Stat()
	if err != nil {
		src.Close()
		return err
	}

	header := make([]byte, len(encMagic)+encIVSize)
	if _, readErr := io.ReadFull(src, header); readErr != nil {
		src.Close()
		// Not encrypted: an already plain file is not an error.
		return nil
	}
	if string(header[:len(encMagic)]) != encMagic {
		src.Close()
		return nil
	}
	if info.Size() < int64(len(header)+encTagSize) {
		src.Close()
		return errors.New("encrypted file is too short")
	}

	iv := header[len(encMagic):]
	block, err := aes.NewCipher(key)
	if err != nil {
		src.Close()
		return err
	}

	cipherLen := info.Size() - int64(len(header)) - encTagSize
	tmp, err := os.CreateTemp(filepath.Dir(path), ".xtcdec-*")
	if err != nil {
		src.Close()
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		tmp.Close()
		_ = os.Remove(tmpName)
	}

	mac := hmac.New(sha256.New, deriveMACKey(key))
	mac.Write(header)
	stream := cipher.NewCTR(block, iv)

	buf := make([]byte, 128*1024)
	left := cipherLen
	for left > 0 {
		want := int64(len(buf))
		if left < want {
			want = left
		}
		n, rerr := io.ReadFull(src, buf[:want])
		if n > 0 {
			out := make([]byte, n)
			stream.XORKeyStream(out, buf[:n])
			if _, werr := tmp.Write(out); werr != nil {
				src.Close()
				cleanup()
				return werr
			}
			mac.Write(buf[:n])
			left -= int64(n)
		}
		if rerr != nil {
			src.Close()
			cleanup()
			return rerr
		}
	}

	tag := make([]byte, encTagSize)
	if _, err := io.ReadFull(src, tag); err != nil {
		src.Close()
		cleanup()
		return errors.New("encrypted file is missing its MAC tag")
	}
	src.Close()

	if !hmac.Equal(mac.Sum(nil), tag) {
		cleanup()
		return errors.New("wrong key or damaged file (authentication failed)")
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	return os.Rename(tmpName, path)
}
