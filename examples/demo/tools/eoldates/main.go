// Command eoldates makes up until when software is supported, counted from
// today, as endoflife.date publishes it: the demo looks the same on any day
// and needs no internet.
package main

import (
	"encoding/json"
	"flag"
	"log"
	"os"
	"time"
)

// release is a version that came out released days ago and ends in ends.
type release struct {
	name           string
	released, ends int
}

func main() {
	out := flag.String("out", "", "the file to write")
	flag.Parse()
	now := time.Now().UTC()
	day := func(in int) string { return now.AddDate(0, 0, in).Format(time.DateOnly) }
	product := func(name, label, category, purl string, rs ...release) map[string]any {
		releases := []any{}
		for _, r := range rs { // the newest first
			releases = append(releases, map[string]any{"name": r.name, "label": r.name, "releaseDate": day(-r.released),
				"isEol": r.ends < 0, "eolFrom": day(r.ends), "isMaintained": r.ends >= 0})
		}
		ids := []any{}
		if purl != "" {
			ids = append(ids, map[string]string{"type": "purl", "id": purl})
		}
		return map[string]any{"name": name, "label": label, "category": category, "aliases": []string{}, "identifiers": ids,
			"links": map[string]string{"html": "https://endoflife.date/" + name}, "releases": releases}
	}
	b, err := json.MarshalIndent(map[string]any{
		"schema_version": "1.2.0", "generated_at": now.Format(time.RFC3339),
		"result": []any{
			product("debian", "Debian", "os", "", release{"13", 300, 1500}, release{"12", 1100, 400}, release{"11", 1900, -120}),
			product("nodejs", "Node.js", "framework", "pkg:generic/node", release{"24", 250, 480}, release{"22", 600, 45}, release{"20", 950, -30}),
			product("postgresql", "PostgreSQL", "database", "pkg:generic/postgresql", release{"18", 100, 1700}, release{"17", 460, 1300}, release{"14", 1500, 60}),
		},
	}, "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	// In one move, so that whoever reads it never sees half of it.
	if err := os.WriteFile(*out+".new", b, 0o644); err != nil {
		log.Fatal(err)
	}
	if err := os.Rename(*out+".new", *out); err != nil {
		log.Fatal(err)
	}
}
