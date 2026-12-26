package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	records "kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

func TestMain(m *testing.M) {
	bcryptCost = bcrypt.MinCost // keep tests fast; the binary test uses the real cost
	os.Exit(contracts.Main(m))
}

func runCLI(t *testing.T, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = runUsers(args, os.Getenv, strings.NewReader(stdin), &out, &errb)
	return code, out.String(), errb.String()
}

// readUsers reads the users beside whatever has the store open.
func readUsers(t *testing.T, dir string) []User {
	t.Helper()
	var out []User
	err := records.Use(t.Context(), records.Options{DataDir: dir, Migrations: migrations}, func(db *records.DB) (err error) {
		out, err = (&store{db}).list(t.Context())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDefaultBcryptCostIs12(t *testing.T) {
	if defaultBcryptCost != 12 {
		t.Fatalf("cost %d", defaultBcryptCost)
	}
}

func TestUsersAddAndList(t *testing.T) {
	dir := t.TempDir()
	code, out, errs := runCLI(t, "secret123\nsecret123\n", "add", "Alice", "--groups", "dev,ops", "--data-dir", dir)
	if code != 0 {
		t.Fatalf("code %d stderr %q", code, errs)
	}
	if !strings.Contains(out, "alice") {
		t.Errorf("stdout %q", out)
	}
	f := readUsers(t, dir)
	if len(f) != 1 || f[0].Username != "alice" || strings.Join(f[0].Groups, ",") != "dev,ops" {
		t.Fatalf("%+v", f)
	}
	if bcrypt.CompareHashAndPassword([]byte(f[0].PasswordHash), []byte("secret123")) != nil {
		t.Error("hash does not match password")
	}
	if f[0].CreatedAt.IsZero() {
		t.Error("createdAt not set")
	}

	code, out, errs = runCLI(t, "", "list", "--data-dir", dir)
	if code != 0 {
		t.Fatalf("list code %d %q", code, errs)
	}
	if !strings.Contains(out, "alice") || !strings.Contains(out, "dev,ops") {
		t.Errorf("list output %q", out)
	}
	if strings.Contains(out, "$2a$") || strings.Contains(out, f[0].PasswordHash) {
		t.Error("list printed a hash")
	}
}

func TestUsersAddFlagsBeforeName(t *testing.T) {
	dir := t.TempDir()
	code, _, errs := runCLI(t, "secret123\nsecret123\n", "add", "--data-dir", dir, "--groups", "dev", "bob")
	if code != 0 {
		t.Fatalf("%d %q", code, errs)
	}
}

func TestUsersAddErrors(t *testing.T) {
	dir := t.TempDir()
	if code, _, _ := runCLI(t, "secret123\nsecret123\n", "add", "alice", "--data-dir", dir); code != 0 {
		t.Fatal("setup failed")
	}
	cases := []struct {
		name  string
		stdin string
		args  []string
		want  string
	}{
		{"duplicate", "secret123\nsecret123\n", []string{"add", "ALICE"}, "exists"},
		{"short", "short\nshort\n", []string{"add", "carol"}, "8 characters"},
		{"mismatch", "secret123\nsecret124\n", []string{"add", "carol"}, "do not match"},
		{"bad name", "secret123\nsecret123\n", []string{"add", "bad name"}, "invalid username"},
		{"bad group", "secret123\nsecret123\n", []string{"add", "carol", "--groups", "Bad"}, "invalid group"},
		{"no name", "", []string{"add"}, "usage"},
		{"no stdin", "", []string{"add", "carol"}, "password"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, _, errs := runCLI(t, c.stdin, append(c.args, "--data-dir", dir)...)
			if code != 1 || !strings.Contains(errs, c.want) {
				t.Fatalf("code %d stderr %q, want %q", code, errs, c.want)
			}
		})
	}
	f := readUsers(t, dir)
	if len(f) != 1 {
		t.Fatalf("failed adds changed users: %+v", f)
	}
}

func TestUsersPasswd(t *testing.T) {
	dir := t.TempDir()
	runCLI(t, "secret123\nsecret123\n", "add", "alice", "--data-dir", dir)
	before := readUsers(t, dir)
	code, _, errs := runCLI(t, "newsecret99\nnewsecret99\n", "passwd", "alice", "--data-dir", dir)
	if code != 0 {
		t.Fatalf("%d %q", code, errs)
	}
	after := readUsers(t, dir)
	if bcrypt.CompareHashAndPassword([]byte(after[0].PasswordHash), []byte("newsecret99")) != nil {
		t.Error("new password not set")
	}
	if !after[0].CreatedAt.Equal(before[0].CreatedAt) {
		t.Error("createdAt changed")
	}
	code, _, errs = runCLI(t, "newsecret99\nnewsecret99\n", "passwd", "ghost", "--data-dir", dir)
	if code != 1 || !strings.Contains(errs, "not found") {
		t.Fatalf("%d %q", code, errs)
	}
}

func TestUsersGroups(t *testing.T) {
	dir := t.TempDir()
	runCLI(t, "secret123\nsecret123\n", "add", "alice", "--groups", "dev", "--data-dir", dir)
	if code, _, errs := runCLI(t, "", "groups", "alice", "ops,admin", "--data-dir", dir); code != 0 {
		t.Fatalf("%d %q", code, errs)
	}
	f := readUsers(t, dir)
	if strings.Join(f[0].Groups, ",") != "ops,admin" {
		t.Fatalf("%v", f[0].Groups)
	}
	if code, _, errs := runCLI(t, "", "groups", "alice", "", "--data-dir", dir); code != 0 {
		t.Fatalf("%d %q", code, errs)
	}
	f = readUsers(t, dir)
	if len(f[0].Groups) != 0 {
		t.Fatalf("not cleared: %v", f[0].Groups)
	}
	if code, _, errs := runCLI(t, "", "groups", "ghost", "a", "--data-dir", dir); code != 1 || !strings.Contains(errs, "not found") {
		t.Fatalf("%d %q", code, errs)
	}
	if code, _, errs := runCLI(t, "", "groups", "alice", "BAD", "--data-dir", dir); code != 1 || !strings.Contains(errs, "invalid group") {
		t.Fatalf("%d %q", code, errs)
	}
	if code, _, errs := runCLI(t, "", "groups", "alice", "--data-dir", dir); code != 1 || !strings.Contains(errs, "usage") {
		t.Fatalf("%d %q", code, errs)
	}
}

func TestUsersRemove(t *testing.T) {
	dir := t.TempDir()
	runCLI(t, "secret123\nsecret123\n", "add", "alice", "--data-dir", dir)
	if code, _, errs := runCLI(t, "", "remove", "alice", "--data-dir", dir); code != 0 {
		t.Fatalf("%d %q", code, errs)
	}
	f := readUsers(t, dir)
	if len(f) != 0 {
		t.Fatalf("%+v", f)
	}
	if code, _, errs := runCLI(t, "", "remove", "alice", "--data-dir", dir); code != 1 || !strings.Contains(errs, "not found") {
		t.Fatalf("%d %q", code, errs)
	}
}

func TestUsersListEmpty(t *testing.T) {
	code, out, _ := runCLI(t, "", "list", "--data-dir", t.TempDir())
	if code != 0 || strings.Contains(out, "alice") {
		t.Fatalf("%d %q", code, out)
	}
}

func TestUsersDataDirFromEnvAndMissing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "d")
	t.Setenv("KIGUMI_DATA_DIR", dir)
	if code, _, errs := runCLI(t, "secret123\nsecret123\n", "add", "alice"); code != 0 {
		t.Fatalf("%d %q", code, errs)
	}
	if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("data dir not created 0700: %v", err)
	}
	t.Setenv("KIGUMI_DATA_DIR", "")
	if code, _, errs := runCLI(t, "", "list"); code != 1 || !strings.Contains(errs, "data-dir") {
		t.Fatalf("%d %q", code, errs)
	}
}

func TestUsersUsage(t *testing.T) {
	if code, _, errs := runCLI(t, "", "bogus"); code != 1 || !strings.Contains(errs, "unknown") {
		t.Fatalf("%d %q", code, errs)
	}
	if code, _, errs := runCLI(t, ""); code != 1 || !strings.Contains(errs, "usage") {
		t.Fatalf("%d %q", code, errs)
	}
}

// The commands work beside the plugin, which has the file for itself, and
// it follows them at once.
func TestUsersBesidePlugin(t *testing.T) {
	dir := t.TempDir()
	s := &store{testDB(t, dir)}
	if code, _, errs := runCLI(t, "secret123\nsecret123\n", "add", "alice", "--data-dir", dir); code != 0 {
		t.Fatalf("%d %q", code, errs)
	}
	if _, ok, err := s.lookup(t.Context(), "alice"); err != nil || !ok {
		t.Errorf("the plugin does not see alice: %v", err)
	}
	was, _ := s.sessionKey(t.Context())
	if code, out, errs := runCLI(t, "", "sign-out", "--data-dir", dir); code != 0 || !strings.Contains(out, "signed everyone out") {
		t.Fatalf("%d %q", code, errs)
	}
	if now, _ := s.sessionKey(t.Context()); bytes.Equal(was, now) {
		t.Error("the plugin keeps the old key")
	}
}
