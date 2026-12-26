package store_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

func TestKeyFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "k")
	if _, err := store.KeyFile(p); err == nil {
		t.Error("a missing file was taken")
	}
	a, err := store.EnsureKeyFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode().Perm())
	}
	if b, err := store.EnsureKeyFile(p); err != nil || !bytes.Equal(a, b) {
		t.Errorf("made a second key: %v", err)
	}
	os.WriteFile(p, []byte("  too short  \n"), 0o600)
	if _, err := store.EnsureKeyFile(p); err == nil {
		t.Error("a short key was taken")
	}
}
