// Package envfile lets a plugin take a secret from a file where it would
// take it from the environment: KIGUMI_TOKEN_FILE in place of KIGUMI_TOKEN.
// Platforms hand secrets over as files (a Kubernetes Secret volume, a
// Compose secret), and many forbid them in the environment, where they show
// in docker inspect and /proc. A plugin's main wraps os.Getenv once:
//
//	os.Exit(realMain(os.Args[1:], envfile.Getenv(os.Getenv), os.Stdout, os.Stderr))
package envfile

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

// Keys are the variables that may come from a file, named by the variable
// with _FILE after it. Only secrets: a value that is not one belongs in the
// environment, where it is seen.
var Keys = []string{"KIGUMI_TOKEN"}

// maxSize bounds a file read for a value: a token, not a document.
const maxSize = 64 << 10

// Getenv is getenv, with each of Keys read from the file its _FILE
// variable names when the variable itself is empty. A variable set
// directly wins. The file's content is the value, without a trailing
// newline, as editors and echo leave one. A file that cannot be read gives
// the empty value, as a missing variable does, and says why on stderr once.
func Getenv(getenv func(string) string) func(string) string {
	return func(key string) string {
		v := getenv(key)
		if v != "" || !slices.Contains(Keys, key) {
			return v
		}
		path := getenv(key + "_FILE")
		if path == "" {
			return ""
		}
		b, err := readFile(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s_FILE: %v\n", key, err)
			return ""
		}
		return strings.TrimRight(string(b), "\r\n")
	}
}

func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", path)
	}
	if st.Size() > maxSize {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxSize)
	}
	return os.ReadFile(path)
}
