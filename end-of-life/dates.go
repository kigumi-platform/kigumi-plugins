package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The public dates, as https://endoflife.date publishes them: which releases
// software has, and how long each is supported.

// maxDates bounds a download, and a file, of dates.
const maxDates = 32 << 20

// The categories of software. What a team chose to run counts by default;
// see defaultCounts.
const (
	catOS          = "os"
	catLanguage    = "language"
	catFramework   = "framework"
	catDatabase    = "database"
	catServer      = "server"
	catApplication = "application"
	catService     = "service"
)

var categories = []string{catOS, catLanguage, catFramework, catDatabase, catServer, catApplication, catService}

// theirCategories are endoflife.date's, by its own words. Devices and
// standards are left out: no image has them.
var theirCategories = map[string]string{"os": catOS, "lang": catLanguage, "framework": catFramework, "database": catDatabase,
	"server-app": catServer, "app": catApplication, "service": catService}

// product is software with dates.
type product struct {
	Name     string    `json:"name"`
	Title    string    `json:"title"`
	Category string    `json:"category"`
	Aliases  []string  `json:"aliases,omitempty"`
	Purls    []string  `json:"purls,omitempty"` // without a version, decoded, in lower case
	CPEs     []string  `json:"cpes,omitempty"`  // vendor:product
	URL      string    `json:"url,omitempty"`
	Releases []release `json:"releases"` // the newest first
}

// release is one of a product's lines, such as PHP 8.4. Its days are in the
// form 2026-06-01, which sorts, and ” when nobody said.
type release struct {
	Name     string `json:"name"`
	Title    string `json:"title,omitempty"`
	Released string `json:"released,omitempty"`
	LTS      bool   `json:"lts,omitempty"`
	LTSFrom  string `json:"ltsFrom,omitempty"`
	// Active is the last day of more than security fixes; ActiveOver that it
	// is over, for one without a day.
	Active     string `json:"active,omitempty"`
	ActiveOver bool   `json:"activeOver,omitempty"`
	// Ends is the last day of support; Ended that it is over, for one
	// without a day.
	Ends  string `json:"ends,omitempty"`
	Ended bool   `json:"ended,omitempty"`
	// Extended is the last day of support that is paid for.
	Extended string `json:"extended,omitempty"`
	Latest   string `json:"latest,omitempty"`
}

// dates are one version of the public dates.
type dates struct {
	Generated time.Time  `json:"generated"` // when their source made them
	Products  []*product `json:"products"`

	byName map[string]*product // and by alias
}

// noDates are what is known without public dates.
func noDates() *dates { return (&dates{}).index() }

func (d *dates) index() *dates {
	d.byName = map[string]*product{}
	for _, p := range d.Products {
		for _, a := range p.Aliases {
			if d.byName[a] == nil {
				d.byName[a] = p
			}
		}
	}
	for _, p := range d.Products { // a name wins over another's alias
		d.byName[p.Name] = p
	}
	return d
}

var (
	softwareRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,78}[a-z0-9])?$`)
	dayRE      = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

const day = "2006-01-02"

func isDay(s string) bool {
	if !dayRE.MatchString(s) {
		return false
	}
	_, err := time.Parse(day, s)
	return err == nil
}

// readDates reads the answer of endoflife.date's /api/v1/products/full. A
// product or release that can't be read is left out: one mistake there must
// not cost all the others.
func readDates(r io.Reader) (*dates, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxDates+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxDates {
		return nil, fmt.Errorf("the dates are larger than %d MiB", maxDates>>20)
	}
	var in struct {
		Schema    string            `json:"schema_version"`
		Generated time.Time         `json:"generated_at"`
		Result    []json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, errors.New("these are not dates as endoflife.date publishes them: " + strings.TrimPrefix(err.Error(), "json: "))
	}
	if major, _, _ := strings.Cut(in.Schema, "."); major != "1" {
		return nil, fmt.Errorf("the dates have schema version %q; version 1 is needed", clip(in.Schema, 20))
	}
	d := &dates{Generated: in.Generated.UTC()}
	seen := map[string]bool{}
	for _, raw := range in.Result {
		if p := readProduct(raw); p != nil && !seen[p.Name] {
			seen[p.Name] = true
			d.Products = append(d.Products, p)
		}
	}
	if len(d.Products) == 0 {
		return nil, errors.New("the dates have no software in them; the address must end in /products/full")
	}
	return d.index(), nil
}

func readProduct(raw json.RawMessage) *product {
	var in struct {
		Name, Label, Category string
		Aliases               []string
		Identifiers           []struct{ Type, ID string }
		Links                 struct{ HTML string }
		Releases              []json.RawMessage
	}
	if json.Unmarshal(raw, &in) != nil || !softwareRE.MatchString(in.Name) || theirCategories[in.Category] == "" {
		return nil
	}
	p := &product{Name: in.Name, Title: clip(in.Label, 80), Category: theirCategories[in.Category], URL: webURL(in.Links.HTML)}
	if p.Title == "" {
		p.Title = p.Name
	}
	for _, a := range in.Aliases {
		if softwareRE.MatchString(a) {
			p.Aliases = append(p.Aliases, a)
		}
	}
	for _, i := range in.Identifiers {
		if len(i.ID) > 500 {
			continue
		}
		switch i.Type {
		case "purl":
			if b := purlBase(i.ID); b != "" {
				if _, q, ok := strings.Cut(i.ID, "?"); ok && strings.HasPrefix(b, "pkg:oci/") {
					b = ociPurl(b, q)
				}
				p.Purls = append(p.Purls, b)
			}
		case "cpe":
			if c := cpeBase(i.ID); c != "" && !slices.Contains(p.CPEs, c) {
				p.CPEs = append(p.CPEs, c)
			}
		}
	}
	for _, raw := range in.Releases {
		if r := readRelease(raw); r != nil {
			p.Releases = append(p.Releases, *r)
		}
	}
	if len(p.Releases) == 0 {
		return nil
	}
	return p
}

func readRelease(raw json.RawMessage) *release {
	var in struct {
		Name, Label, ReleaseDate   string
		IsLts, IsEoas, IsEol       bool
		LtsFrom, EoasFrom, EolFrom string
		EoesFrom                   string
		Latest                     struct{ Name string }
	}
	if json.Unmarshal(raw, &in) != nil || in.Name == "" || len(in.Name) > 80 {
		return nil
	}
	for _, d := range []string{in.ReleaseDate, in.LtsFrom, in.EoasFrom, in.EolFrom, in.EoesFrom} {
		if d != "" && !isDay(d) {
			return nil
		}
	}
	r := &release{Name: strings.ToLower(in.Name), Title: clip(in.Label, 80), Released: in.ReleaseDate, LTS: in.IsLts, LTSFrom: in.LtsFrom,
		Active: in.EoasFrom, ActiveOver: in.IsEoas && in.EoasFrom == "", Ends: in.EolFrom, Ended: in.IsEol && in.EolFrom == "",
		Extended: in.EoesFrom, Latest: clip(in.Latest.Name, 80)}
	if r.Title == r.Name {
		r.Title = ""
	}
	return r
}

func webURL(s string) string {
	if u, err := url.Parse(s); err != nil || u.Scheme != "https" || u.Host == "" || len(s) > 500 {
		return ""
	}
	return s
}

// purlBase is a package URL without its version and what follows, decoded
// and in lower case: pkg:npm/@angular/core of pkg:npm/%40angular/core@17.1.
func purlBase(s string) string {
	s, _, _ = strings.Cut(s, "#")
	s, _, _ = strings.Cut(s, "?")
	if !strings.HasPrefix(s, "pkg:") {
		return ""
	}
	if i := strings.LastIndex(s, "@"); i > strings.LastIndex(s, "/") {
		s = s[:i]
	}
	d, err := url.PathUnescape(s)
	if err != nil {
		return ""
	}
	return strings.ToLower(d)
}

// ociPurl adds to pkg:oci/name the repository its query tells, so that it is
// pkg:oci/quay.io/argoproj/argocd. Some give the repository with the name,
// some without.
func ociPurl(base, query string) string {
	q, err := url.ParseQuery(query)
	repo := strings.ToLower(strings.Trim(q.Get("repository_url"), "/"))
	if err != nil || repo == "" {
		return base
	}
	name := strings.TrimPrefix(base, "pkg:oci/")
	if repo == name || strings.HasSuffix(repo, "/"+name) {
		return "pkg:oci/" + repo
	}
	return "pkg:oci/" + repo + "/" + name
}

// cpeBase is the vendor and product of a CPE, in either of its forms.
func cpeBase(s string) string {
	s = strings.ToLower(s)
	var parts []string
	if t, ok := strings.CutPrefix(s, "cpe:2.3:"); ok {
		parts = strings.Split(t, ":")
	} else if t, ok := strings.CutPrefix(s, "cpe:/"); ok {
		parts = strings.Split(t, ":")
	}
	if len(parts) < 3 || parts[1] == "" || parts[2] == "" || parts[2] == "*" {
		return ""
	}
	return parts[1] + ":" + parts[2]
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
