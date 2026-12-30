package main

import (
	"cmp"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/glob"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/imageref"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
)

// Which software with dates an image has, of all the parts its SBOM lists.

//go:embed rules.yaml
var knownYAML []byte

// known are the plugin's own rules, from rules.yaml.
type knownRules struct {
	OS         map[string]string `yaml:"os"`
	Categories map[string]string `yaml:"categories"`
	Packages   []*packageRule    `yaml:"packages"`
	Programs   []*programRule    `yaml:"programs"`
	JDKs       []string          `yaml:"jdks"`
	Images     map[string]string `yaml:"images"`
	Helpers    []string          `yaml:"helpers"`
	Libraries  []string          `yaml:"libraries"`
}

type packageRule struct {
	Software string   `yaml:"software"`
	Types    []string `yaml:"types"`
	Name     string   `yaml:"name"`
	Version  string   `yaml:"version"`
	Example  example  `yaml:"example"`

	name, version *regexp.Regexp
}

type programRule struct {
	Software string  `yaml:"software"`
	Package  string  `yaml:"package"`
	Path     string  `yaml:"path"`
	Example  example `yaml:"example"`
}

type example struct{ Purl, Version, Path, Release string }

var known = func() *knownRules {
	var k knownRules
	if err := yaml.Unmarshal(knownYAML, &k); err != nil {
		panic("rules.yaml: " + err.Error())
	}
	for _, r := range k.Packages {
		r.name, r.version = regexp.MustCompile(r.Name), regexp.MustCompile(r.Version)
	}
	return &k
}()

// How software was found.
const (
	fromPackage = "package" // a part of the SBOM, or what a source said runs
	fromImage   = "image"   // the image's name and tag
	fromOS      = "os"
)

// Why software doesn't count.
const (
	leftOutHelper   = "helper"
	leftOutLibrary  = "library"
	leftOutCategory = "category"
	leftOutConfig   = "config"
	leftOutRule     = "rule" // a SoftwareSupport's counts: false
)

// found is software with dates that an image or a service has.
type found struct {
	Software  string   `json:"software"`
	Title     string   `json:"title"`
	Category  string   `json:"category"`
	Version   string   `json:"version"`
	Release   string   `json:"release,omitempty"` // '' when the dates don't have the version
	From      string   `json:"from"`
	Locations []string `json:"locations,omitempty"`
	// LeftOut is why it doesn't count, '' when it does.
	LeftOut string `json:"leftOut,omitempty"`
}

// matcher finds the software with dates.
type matcher struct {
	d     *dates
	rules *rules
	count countConfig
	purls map[string]*product
	cpes  map[string]*product
}

func newMatcher(d *dates, rs *rules, count countConfig) *matcher {
	m := &matcher{d: d, rules: rs, count: count, purls: map[string]*product{}, cpes: map[string]*product{}}
	for _, p := range d.Products {
		for _, id := range p.Purls {
			// Two products can have one id. The one it is named after has it.
			if m.purls[id] == nil || id[strings.LastIndex(id, "/")+1:] == p.Name {
				m.purls[id] = p
			}
		}
		for _, id := range p.CPEs {
			if m.cpes[id] == nil || strings.HasSuffix(id, ":"+p.Name) {
				m.cpes[id] = p
			}
		}
	}
	return m
}

// own is a product for software only the company knows, its versions as the
// releases.
func (r *supportRule) own() *product {
	p := &product{Name: r.Software, Title: cmp.Or(r.Title, r.Software), Category: cmp.Or(r.Category, catApplication)}
	for _, v := range r.Versions {
		p.Releases = append(p.Releases, release{Name: strings.ToLower(v.Version)})
	}
	return p
}

// product is the software of a name, public or the company's own.
func (m *matcher) product(name string) *product {
	if p := m.d.byName[name]; p != nil {
		return p
	}
	if r := m.rules.by[name]; r != nil {
		return r.own()
	}
	return nil
}

// hit is software with dates among an image's parts. It is kept: whether it
// counts and which release it is depend on the day's dates and settings.
type hit struct {
	Software  string   `json:"s"`
	Version   string   `json:"v"` // as the source has it
	From      string   `json:"f"`
	Locations []string `json:"l,omitempty"`
	Helper    bool     `json:"h,omitempty"`
}

// fingerprint changes when identify can find something else.
func (m *matcher) fingerprint() string {
	h := sha256.New()
	h.Write(knownYAML)
	e := json.NewEncoder(h)
	for _, p := range m.d.Products {
		e.Encode([]any{p.Name, p.Category == catOS, p.Aliases, p.Purls, p.CPEs})
	}
	for _, r := range m.rules.inOrder {
		if len(r.Match.Packages) > 0 {
			e.Encode([]any{r.Software, r.Match.Packages})
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:12])
}

// identify finds the software with dates in c.
func (m *matcher) identify(c *software.Contents) []hit {
	var out []hit
	if p, version := m.system(c.OS); p != nil {
		out = append(out, hit{Software: p.Name, Version: version, From: fromOS})
	}
	for i := range c.Software {
		part := &c.Software[i]
		if part.Version == "" {
			continue
		}
		if p := m.part(part); p != nil {
			helper := len(part.Locations) > 0 && !slices.ContainsFunc(part.Locations, func(l string) bool { return !isHelper(l) })
			out = append(out, hit{p.Name, part.Version, fromPackage, part.Locations, helper})
		}
	}
	return out
}

// judge says what the hits of an image are today, with the main software its
// name tells when they lack it. image has its tag.
func (m *matcher) judge(hits []hit, image string) []found {
	var out []found
	at := map[string]int{}
	add := func(p *product, version, from string, locations []string, leftOut string) {
		rel := releaseOf(p, m.cleaned(p, version))
		version = shown(m.cleaned(p, version))
		if leftOut == "" {
			leftOut = m.leftOut(p)
		}
		key := p.Name + "\x00" + version
		i, again := at[key]
		if !again {
			i = len(out)
			at[key] = i
			f := found{Software: p.Name, Title: cmp.Or(m.title(p), p.Title), Category: m.category(p), Version: version, From: from, LeftOut: leftOut}
			if rel != nil {
				f.Release = rel.Name
			}
			out = append(out, f)
		}
		f := &out[i]
		if leftOut == "" { // one that counts is enough
			f.LeftOut = ""
		}
		for _, l := range locations {
			if len(f.Locations) < software.MaxLocations && !slices.Contains(f.Locations, l) {
				f.Locations = append(f.Locations, l)
			}
		}
	}
	for _, h := range hits {
		if p := m.product(h.Software); p != nil {
			helper := ""
			if h.Helper {
				helper = leftOutHelper
			}
			add(p, h.Version, h.From, h.Locations, helper)
		}
	}
	if p, version := m.image(image); p != nil && !slices.ContainsFunc(out, func(f found) bool {
		return f.Software == p.Name && f.LeftOut != leftOutHelper || p.Category == catOS && f.Category == catOS
	}) {
		// A tag that is no version, such as latest or stable, says nothing.
		if releaseOf(p, version) != nil {
			add(p, version, fromImage, nil, "")
		}
	}
	slices.SortFunc(out, func(a, b found) int {
		return cmp.Or(cmp.Compare(slices.Index(categories, a.Category), slices.Index(categories, b.Category)), strings.Compare(a.Title, b.Title), strings.Compare(a.Version, b.Version))
	})
	return out
}

func isHelper(location string) bool {
	return slices.ContainsFunc(known.Helpers, func(g string) bool { return glob.Match(g, location) })
}

func (m *matcher) title(p *product) string {
	if r := m.rules.by[p.Name]; r != nil {
		return r.Title
	}
	return ""
}

func (m *matcher) category(p *product) string {
	if r := m.rules.by[p.Name]; r != nil && r.Category != "" {
		return r.Category
	}
	return cmp.Or(known.Categories[p.Name], p.Category)
}

// leftOut is why software doesn't count wherever it is, ” when it does.
func (m *matcher) leftOut(p *product) string {
	r := m.rules.by[p.Name]
	switch {
	case r.leftOut():
		return leftOutRule
	case r != nil && r.Counts != nil:
		return "" // the company wants it to
	case slices.Contains(m.count.Ignore, p.Name):
		return leftOutConfig
	case slices.Contains(known.Libraries, p.Name):
		return leftOutLibrary
	case !slices.Contains(m.count.Categories, m.category(p)):
		return leftOutCategory
	}
	return ""
}

// cleaned is a version as p's releases are written.
func (m *matcher) cleaned(p *product, version string) string {
	if slices.Contains(known.JDKs, p.Name) {
		if v, old := strings.CutPrefix(version, "1."); old {
			return v
		}
	}
	return version
}

// shown is a version as people know it, without what a distribution adds:
// 11.8.10 of 1:11.8.10+maria~ubu2404.
func shown(v string) string {
	if i := strings.IndexByte(v, ':'); i >= 0 {
		v = v[i+1:]
	}
	if t, ok := strings.CutPrefix(v, "go"); ok && t != "" && t[0] >= '0' && t[0] <= '9' {
		v = t
	}
	if i := strings.IndexAny(v, "+~"); i > 0 {
		v = v[:i]
	}
	if i := strings.IndexByte(v, '-'); i > 0 && strings.Contains(v[:i], ".") {
		v = v[:i]
	}
	return clip(v, 60)
}

// system is the operating system.
func (m *matcher) system(os *software.OS) (*product, string) {
	if os == nil || os.Version == "" {
		return nil, ""
	}
	name := strings.ToLower(os.Name)
	p := m.d.byName[cmp.Or(known.OS[name], name)]
	if p == nil || p.Category != catOS {
		return nil, ""
	}
	// CentOS Stream calls itself CentOS.
	if p.Name == "centos" && releaseOf(p, os.Version) == nil && m.d.byName["centos-stream"] != nil {
		p = m.d.byName["centos-stream"]
	}
	return p, os.Version
}

// part is the software a part of an SBOM is, nil when it has no dates of
// its own.
func (m *matcher) part(s *software.Part) *product {
	base := purlBase(s.Purl)
	for _, r := range m.rules.inOrder {
		if r.Match.hasPackage(base) {
			return m.product(r.Software)
		}
	}
	kind, path, _ := strings.Cut(strings.TrimPrefix(base, "pkg:"), "/")
	switch kind {
	case "deb", "rpm", "apk", "alpm":
		name := path[strings.LastIndex(path, "/")+1:]
		for _, r := range known.Packages {
			if slices.Contains(r.Types, kind) && r.name.MatchString(name) && r.version.MatchString(strings.ToLower(s.Version)) && installed(name, s.Locations) {
				return m.d.byName[r.Software]
			}
		}
		return nil // supported as long as the operating system
	}
	for _, r := range known.Programs {
		if glob.Match(r.Package, base) && (r.Path == "" || slices.ContainsFunc(s.Locations, func(l string) bool { return glob.Match(r.Path, l) })) {
			return m.d.byName[r.Software]
		}
	}
	if kind == "golang" {
		return nil // a module of a product, such as its client, isn't the product
	}
	if p := m.purls[base]; p != nil {
		return p
	}
	if p := m.d.byName[path]; kind == "generic" && p != nil {
		return p // a program, not a library of the same name
	}
	return m.cpes[cpeBase(s.CPE)]
}

// installed says whether a package is one itself, as far as its locations
// tell. Some SBOMs also list the source packages: postgresql-19 for a client
// library built from it, in an image that runs PostgreSQL 17.
func installed(name string, locations []string) bool {
	const info = "/var/lib/dpkg/info/"
	listed := false
	for _, l := range locations {
		if file, ok := strings.CutPrefix(l, info); ok {
			if strings.HasPrefix(file, name+".") || strings.HasPrefix(file, name+":") {
				return true
			}
			listed = true
		}
	}
	return !listed
}

// image is the main software of an image, by its name, and the version its
// tag gives.
func (m *matcher) image(image string) (*product, string) {
	ref, err := imageref.Parse(image)
	if err != nil || ref.Tag == "" {
		return nil, ""
	}
	name := strings.ToLower(ref.Name())
	for _, r := range m.rules.inOrder {
		if r.Match.hasImage(name) {
			return m.product(r.Software), ref.Tag
		}
	}
	if p := m.d.byName[known.Images[name]]; p != nil {
		return p, ref.Tag
	}
	// A registry that mirrors Docker Hub keeps its official images' path.
	if i := strings.LastIndex(name, "/library/"); i >= 0 {
		short := name[i+len("/library/"):]
		if p := m.d.byName[known.Images["docker.io/library/"+short]]; p != nil {
			return p, ref.Tag
		}
		if p := m.purls["pkg:docker/library/"+short]; p != nil {
			return p, ref.Tag
		}
		return m.d.byName[short], ref.Tag
	}
	if hub, ok := strings.CutPrefix(name, "docker.io/"); ok {
		if p := m.purls["pkg:docker/"+hub]; p != nil {
			return p, ref.Tag
		}
	}
	return m.purls["pkg:oci/"+name], ref.Tag
}

// ---- what counts ----

// countConfig is which software counts for a service.
type countConfig struct {
	Categories []string `json:"categories"`
	Ignore     []string `json:"ignore"`
}

var defaultCounts = []string{catOS, catLanguage, catFramework, catDatabase, catServer}

func (c *countConfig) check() error {
	for i, x := range c.Categories {
		if !slices.Contains(categories, x) {
			return fmt.Errorf("count.categories[%d]: %q is not one of %s", i, x, strings.Join(categories, ", "))
		}
	}
	if len(c.Ignore) > maxIgnore {
		return fmt.Errorf("count.ignore: at most %d", maxIgnore)
	}
	for i, x := range c.Ignore {
		if !softwareRE.MatchString(x) {
			return fmt.Errorf("count.ignore[%d]: %q is not software's short name, such as php", i, x)
		}
	}
	return nil
}

const maxIgnore = 200
