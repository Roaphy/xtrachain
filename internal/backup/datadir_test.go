package backup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckDatadirReadCatchesSearchDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	root := t.TempDir()
	sub := filepath.Join(root, "shop")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "users.ibd"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sub, 0o755) })
	if err := CheckDatadirRead(root, "xtrachain"); err == nil {
		t.Fatal("a directory without search permission was accepted")
	}
}

func TestCheckDatadirReadAcceptsReadableTree(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "ibdata1"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckDatadirRead(root, "xtrachain"); err != nil {
		t.Fatalf("a readable datadir was refused: %v", err)
	}
}
