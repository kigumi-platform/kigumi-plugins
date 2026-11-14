package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// readKinds reads the schemas of kinds that are not built in (config
// extraKindSchemas): files, or directories of *.yaml, *.yml and *.json
// files, hidden directories skipped, as kigumi catalog validate
// --extra-kind-schemas reads them.
func readKinds(paths []string) ([]catalogspec.Kind, error) {
	var kinds []catalogspec.Kind
	read := func(file string) error {
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		k, err := catalogspec.ParseKind(b)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		kinds = append(kinds, k)
		return nil
	}
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			if err := read(p); err != nil {
				return nil, err
			}
			continue
		}
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case d.IsDir() && path != p && strings.HasPrefix(d.Name(), "."):
				return filepath.SkipDir
			case d.IsDir():
				return nil
			}
			switch filepath.Ext(path) {
			case ".yaml", ".yml", ".json":
				return read(path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return kinds, nil
}
