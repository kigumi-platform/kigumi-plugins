package envfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGetenv(t *testing.T) {
	dir := t.TempDir()
	tok := filepath.Join(dir, "token")
	os.WriteFile(tok, []byte("from-file\n"), 0o600)
	big := filepath.Join(dir, "big")
	os.WriteFile(big, []byte(strings.Repeat("x", maxSize+1)), 0o600)
	env := func(vars map[string]string) func(string) string {
		return Getenv(func(k string) string { return vars[k] })
	}
	for _, tc := range []struct {
		name string
		vars map[string]string
		key  string
		want string
	}{
		{"file", map[string]string{"KIGUMI_TOKEN_FILE": tok}, "KIGUMI_TOKEN", "from-file"},
		{"variable wins", map[string]string{"KIGUMI_TOKEN": "direct", "KIGUMI_TOKEN_FILE": tok}, "KIGUMI_TOKEN", "direct"},
		{"neither", map[string]string{}, "KIGUMI_TOKEN", ""},
		{"missing file", map[string]string{"KIGUMI_TOKEN_FILE": filepath.Join(dir, "none")}, "KIGUMI_TOKEN", ""},
		{"directory", map[string]string{"KIGUMI_TOKEN_FILE": dir}, "KIGUMI_TOKEN", ""},
		{"too big", map[string]string{"KIGUMI_TOKEN_FILE": big}, "KIGUMI_TOKEN", ""},
		{"not a secret", map[string]string{"KIGUMI_CORE_FILE": tok}, "KIGUMI_CORE", ""},
		{"other variables pass", map[string]string{"KIGUMI_CORE": "http://core"}, "KIGUMI_CORE", "http://core"},
	} {
		if got := env(tc.vars)(tc.key); got != tc.want {
			t.Errorf("%s: %s = %q; want %q", tc.name, tc.key, got, tc.want)
		}
	}
}
