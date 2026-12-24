// Package teamsecret finds the secrets catalog entities name, such as a
// Webhook's signing secret, in a plugin's secrets directory: each owner
// group has a folder of its own, <secretsDir>/<namespace>/<group>/<name>,
// so an entity can only name its owner's secrets. A team that could name
// any file could point another team's token at its own endpoint.
//
// The platform fills the folders, such as from a Kubernetes Secret per
// team mounted at its path, or Vault agent writing each team's secrets
// there. Secrets are read on each use, so they rotate in place.
package teamsecret

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// NameRE is what a secret's name may be.
var NameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

var (
	groupRE = regexp.MustCompile(`^group:([a-z0-9][a-z0-9._-]*)/([a-z0-9][a-z0-9._-]*)$`)

	// ErrNoDir is a plugin without a secrets directory.
	ErrNoDir = errors.New("no secretsDir is configured")
)

// MaxBytes is the largest secret file read.
const MaxBytes = 64 << 10

// Path is where the secret name of the group owner (a full ref, such as
// group:default/dev) is under dir.
func Path(dir, owner, name string) (string, error) {
	if dir == "" {
		return "", ErrNoDir
	}
	m := groupRE.FindStringSubmatch(strings.ToLower(owner))
	if m == nil || strings.Contains(m[1], "..") || strings.Contains(m[2], "..") {
		return "", fmt.Errorf("%q is not a group", owner)
	}
	if !NameRE.MatchString(name) || strings.Contains(name, "..") {
		return "", fmt.Errorf("%q is not a secret's name", name)
	}
	return filepath.Join(dir, m[1], m[2], name), nil
}

// Folder is where owner's secrets are under dir, for messages to the
// platform team: relative to dir, such as default/dev.
func Folder(owner string) string {
	if m := groupRE.FindStringSubmatch(strings.ToLower(owner)); m != nil {
		return m[1] + "/" + m[2]
	}
	return "?"
}

// Read reads owner's secret name under dir, without its trailing newline.
// Errors name the secret and its folder, never its content.
func Read(dir, owner, name string) (string, error) {
	p, err := Path(dir, owner, name)
	if err != nil {
		return "", err
	}
	f, err := os.Open(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("no secret %s in %s's folder (%s)", name, owner, Folder(owner))
		}
		return "", fmt.Errorf("secret %s of %s can't be read", name, owner)
	}
	defer f.Close()
	b := make([]byte, MaxBytes+1)
	n, _ := f.Read(b)
	if n > MaxBytes {
		return "", fmt.Errorf("secret %s of %s is larger than %d bytes", name, owner, MaxBytes)
	}
	return strings.TrimSuffix(strings.TrimSuffix(string(b[:n]), "\n"), "\r"), nil
}

// Exists reports whether owner's secret name is under dir, without
// reading it: for validators, which look at presence only.
func Exists(dir, owner, name string) (bool, error) {
	p, err := Path(dir, owner, name)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(p)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
