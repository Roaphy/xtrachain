package config

import (
	"strings"
	"testing"
)

func FuzzCleanPath(f *testing.F) {
	for _, seed := range []string{
		"",
		"/var/backups/",
		"/var//backups",
		"a//b/",
		".",
		"../x",
		"/a/../b",
		"//",
		"C:/data//mysql/",
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, input string) {
		got := CleanPath(input)
		if again := CleanPath(got); again != got {
			t.Fatalf("CleanPath(%q) = %q, second call = %q", input, got, again)
		}
		if got != "" && got != "/" && strings.HasSuffix(got, "/") {
			t.Fatalf("CleanPath(%q) = %q has a trailing slash", input, got)
		}
		if strings.Contains(got, "//") {
			t.Fatalf("CleanPath(%q) = %q has a doubled separator", input, got)
		}
	})
}
