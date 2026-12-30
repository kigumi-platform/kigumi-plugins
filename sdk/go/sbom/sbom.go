// Package sbom reads software bills of materials into what
// software-source.v1 answers: SPDX 2.2 and 2.3, and CycloneDX 1.4 to 1.7, in
// JSON, bare or in an attestation (in-toto, DSSE or a Sigstore bundle).
//
//	doc, err := sbom.Read(body)
//	doc.Software // the parts, with versions and where each is
//
// Whoever can push an image writes its SBOM, so nothing in one is trusted:
// Read bounds its size, depth and parts, and answers an error for the rest.
// It doesn't check signatures.
package sbom

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
)

const (
	// MaxBytes is the largest SBOM read, unpacked.
	MaxBytes = 32 << 20
	// maxNested is how deep CycloneDX's components in components are read.
	maxNested = 20
	// maxWraps is how many envelopes an SBOM can be in.
	maxWraps = 4
	// maxRead is how many parts are looked at, before those said twice are
	// put together.
	maxRead = 200000
)

var (
	// ErrTooLarge is an SBOM over MaxBytes.
	ErrTooLarge = errors.New("the SBOM is too large")
	// ErrFormat is what is no SBOM in a format Read takes.
	ErrFormat = errors.New("not an SPDX 2.2 or 2.3, or CycloneDX 1.4 to 1.7, SBOM in JSON")
)

// Document is an SBOM.
type Document struct {
	Format   string    // such as SPDX-2.3 or CycloneDX-1.6
	Tool     string    // what made it, such as syft 1.58.0
	Created  time.Time // zero when it doesn't tell
	OS       *software.OS
	Software []software.Part
	// Subjects are the digests an attestation is about, as sha256:<hex>. A
	// bare SBOM has none.
	Subjects []string
}

// Predicate says whether an attestation's predicate type is an SBOM's.
func Predicate(t string) bool {
	return t == "https://spdx.dev/Document" || strings.HasPrefix(t, "https://spdx.dev/Document/") ||
		t == "https://cyclonedx.org/bom" || strings.HasPrefix(t, "https://cyclonedx.org/bom/")
}

// MediaType says whether a media type is a bare SBOM's.
func MediaType(t string) bool {
	t, _, _ = strings.Cut(t, ";")
	switch t {
	case "application/spdx+json", "text/spdx+json", "application/vnd.cyclonedx+json":
		return true
	}
	return false
}

// ReadFrom is Read of what r has, at most MaxBytes of it.
func ReadFrom(r io.Reader) (*Document, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxBytes+1))
	if err != nil {
		return nil, err
	}
	return Read(b)
}

// Read reads an SBOM, which can be gzipped.
func Read(b []byte) (*Document, error) {
	if len(b) > 2 && b[0] == 0x1f && b[1] == 0x8b {
		z, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, ErrFormat
		}
		if b, err = io.ReadAll(io.LimitReader(z, MaxBytes+1)); err != nil {
			return nil, ErrFormat
		}
	}
	if len(b) > MaxBytes {
		return nil, ErrTooLarge
	}
	var subjects []string
	for range maxWraps {
		var w wrap
		if err := json.Unmarshal(b, &w); err != nil {
			return nil, ErrFormat
		}
		var doc *Document
		var err error
		switch {
		case w.SPDXVersion != "":
			doc, err = readSPDX(b, w.SPDXVersion)
		case w.BOMFormat == "CycloneDX":
			doc, err = readCycloneDX(b, w.SpecVersion)
		case w.Envelope != nil:
			b = *w.Envelope
			continue
		case len(w.Payload) > 0:
			b = w.Payload
			continue
		case w.PredicateType != "" && len(w.Predicate) > 0:
			if !Predicate(w.PredicateType) {
				return nil, ErrFormat
			}
			for _, s := range w.Subject {
				if d := s.Digest["sha256"]; d != "" {
					subjects = append(subjects, "sha256:"+d)
				}
			}
			b = w.Predicate
			continue
		default:
			return nil, ErrFormat
		}
		if err != nil {
			return nil, err
		}
		doc.Subjects = subjects
		return doc, nil
	}
	return nil, ErrFormat
}

// wrap is what tells an SBOM, and each envelope one can be in.
type wrap struct {
	SPDXVersion string `json:"spdxVersion"`
	BOMFormat   string `json:"bomFormat"`
	SpecVersion string `json:"specVersion"`

	Envelope *json.RawMessage `json:"dsseEnvelope"` // a Sigstore bundle
	Payload  []byte           `json:"payload"`      // DSSE

	// An in-toto statement.
	PredicateType string          `json:"predicateType"`
	Predicate     json.RawMessage `json:"predicate"`
	Subject       []struct {
		Digest map[string]string `json:"digest"`
	} `json:"subject"`
}

// date reads a time, zero when it is none.
func date(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || t.Year() <= 1970 {
		return time.Time{}
	}
	return t.UTC()
}

// ---- SPDX ----

type spdxPackage struct {
	ID         string `json:"SPDXID"`
	Name       string `json:"name"`
	Version    string `json:"versionInfo"`
	Purpose    string `json:"primaryPackagePurpose"`
	SourceInfo string `json:"sourceInfo"`
	Refs       []struct {
		Type    string `json:"referenceType"`
		Locator string `json:"referenceLocator"`
	} `json:"externalRefs"`
}

func readSPDX(b []byte, version string) (*Document, error) {
	if version != "SPDX-2.2" && version != "SPDX-2.3" {
		return nil, ErrFormat
	}
	var in struct {
		CreationInfo struct {
			Created  string   `json:"created"`
			Creators []string `json:"creators"`
		} `json:"creationInfo"`
		Packages []spdxPackage `json:"packages"`
		Files    []struct {
			ID   string `json:"SPDXID"`
			Name string `json:"fileName"`
		} `json:"files"`
		Relationships []struct {
			From    string `json:"spdxElementId"`
			Type    string `json:"relationshipType"`
			To      string `json:"relatedSpdxElement"`
			Comment string `json:"comment"`
		} `json:"relationships"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, ErrFormat
	}
	doc := &Document{Format: version, Created: date(in.CreationInfo.Created)}
	var tools []string
	for _, c := range in.CreationInfo.Creators {
		if t, ok := strings.CutPrefix(c, "Tool: "); ok {
			tools = append(tools, toolName(t))
		}
	}
	doc.Tool = strings.Join(tools, ", ")
	// Where a package is: Syft writes the file that shows it as a relationship
	// OTHER, with this comment. BuildKit's SBOMs have only that.
	files, places := map[string]string{}, map[string][]string{}
	for _, r := range in.Relationships {
		if r.Type == "OTHER" && strings.HasPrefix(r.Comment, "evident-by") {
			files[r.To] = ""
		}
	}
	for _, f := range in.Files {
		if _, ok := files[f.ID]; ok {
			files[f.ID] = "/" + strings.TrimPrefix(strings.TrimPrefix(f.Name, "."), "/")
		}
	}
	for _, r := range in.Relationships {
		if f := files[r.To]; f != "" && r.Type == "OTHER" && strings.HasPrefix(r.Comment, "evident-by") {
			places[r.From] = append(places[r.From], f)
		}
	}
	var found systems
	for i, p := range in.Packages {
		if i == maxRead {
			return nil, ErrTooLarge
		}
		switch p.Purpose {
		case "OPERATING-SYSTEM":
			found.told = &software.OS{Name: osName(p.Name), Version: told(p.Version)}
			continue
		case "CONTAINER", "FILE", "SOURCE":
			continue // the image itself, or no software of its own
		}
		part := software.Part{Name: p.Name, Version: told(p.Version), Locations: append(spdxPaths(p.SourceInfo), places[p.ID]...)}
		for _, r := range p.Refs {
			switch {
			case r.Type == "purl" && part.Purl == "":
				part.Purl = r.Locator
			case r.Type == "cpe23Type" && part.CPE == "":
				part.CPE = r.Locator
			}
		}
		if strings.HasPrefix(part.Purl, "pkg:oci/") {
			continue
		}
		found.see(part.Purl)
		doc.Software = append(doc.Software, part)
	}
	doc.OS = found.os()
	return doc, nil
}

// told is a value, "" for SPDX's words for none.
func told(s string) string {
	if s == "NOASSERTION" || s == "NONE" {
		return ""
	}
	return s
}

// spdxPaths are the paths Syft writes after what it found a package by:
// "acquired package info from ...: /usr/bin/a, /usr/bin/b".
func spdxPaths(info string) []string {
	_, list, ok := strings.Cut(info, ": ")
	if !ok {
		return nil
	}
	var out []string
	for _, p := range strings.Split(list, ", ") {
		if strings.HasPrefix(p, "/") {
			out = append(out, p)
		}
	}
	return out
}

var toolRE = regexp.MustCompile(`^(.+?)-v?([0-9][^ ]*)$`)

// toolName is a tool as people read it: syft 1.58.0 for syft-v1.58.0.
func toolName(s string) string {
	s = strings.TrimSpace(s)
	if m := toolRE.FindStringSubmatch(s); m != nil {
		return m[1] + " " + m[2]
	}
	return s
}

// ---- CycloneDX ----

type component struct {
	Type       string      `json:"type"`
	Group      string      `json:"group"`
	Name       string      `json:"name"`
	Version    string      `json:"version"`
	Purl       string      `json:"purl"`
	CPE        string      `json:"cpe"`
	Components []component `json:"components"`
	Properties []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"properties"`
	Evidence struct {
		Occurrences []struct {
			Location string `json:"location"`
		} `json:"occurrences"`
	} `json:"evidence"`
}

// locationRE is a property that tells where a component is: Syft's and
// Trivy's.
var locationRE = regexp.MustCompile(`^(syft:location:[0-9]+:path|aquasecurity:trivy:FilePath)$`)

func (c *component) part() software.Part {
	p := software.Part{Name: c.Name, Version: c.Version, Purl: c.Purl, CPE: c.CPE}
	if c.Group != "" {
		p.Name = c.Group + "/" + c.Name
	}
	for _, o := range c.Evidence.Occurrences {
		p.Locations = append(p.Locations, o.Location)
	}
	for _, x := range c.Properties {
		if locationRE.MatchString(x.Name) {
			p.Locations = append(p.Locations, x.Value)
		}
	}
	return p
}

var cycloneVersions = map[string]bool{"1.4": true, "1.5": true, "1.6": true, "1.7": true}

func readCycloneDX(b []byte, version string) (*Document, error) {
	if !cycloneVersions[version] {
		return nil, ErrFormat
	}
	var in struct {
		Metadata struct {
			Timestamp string          `json:"timestamp"`
			Tools     json.RawMessage `json:"tools"`
		} `json:"metadata"`
		Components []component `json:"components"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, ErrFormat
	}
	doc := &Document{Format: "CycloneDX-" + version, Created: date(in.Metadata.Timestamp), Tool: cycloneTools(in.Metadata.Tools)}
	var found systems
	n := 0
	var walk func(cs []component, depth int) error
	walk = func(cs []component, depth int) error {
		if depth > maxNested {
			return fmt.Errorf("%w: components are nested too deep", ErrFormat)
		}
		for i := range cs {
			c := &cs[i]
			if n++; n > maxRead {
				return ErrTooLarge
			}
			switch {
			case c.Type == "operating-system":
				found.told = &software.OS{Name: osName(c.Name), Version: c.Version}
			case c.Type == "file", c.Type == "container", strings.HasPrefix(c.Purl, "pkg:oci/"):
			default:
				found.see(c.Purl)
				doc.Software = append(doc.Software, c.part())
			}
			if err := walk(c.Components, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(in.Components, 1); err != nil {
		return nil, err
	}
	doc.OS = found.os()
	return doc, nil
}

// cycloneTools are the tools as either form has them: a list, or since 1.5
// components.
func cycloneTools(raw json.RawMessage) string {
	type tool struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	var list []tool
	if json.Unmarshal(raw, &list) != nil {
		var in struct {
			Components []tool `json:"components"`
		}
		json.Unmarshal(raw, &in)
		list = in.Components
	}
	var out []string
	for _, t := range list {
		if s := strings.TrimSpace(t.Name + " " + strings.TrimPrefix(t.Version, "v")); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, ", ")
}

// ---- operating system ----

// systems finds the operating system: the one the SBOM tells, else the one
// most of its packages are of.
type systems struct {
	told *software.OS
	seen map[software.OS]int
}

// see counts the operating system a package's purl names, in the qualifier
// distro (debian-12.15) or in os_name and os_version, as BuildKit does.
func (s *systems) see(purl string) {
	if s.told != nil || !strings.HasPrefix(purl, "pkg:deb/") && !strings.HasPrefix(purl, "pkg:rpm/") && !strings.HasPrefix(purl, "pkg:apk/") {
		return
	}
	_, query, _ := strings.Cut(purl, "?")
	query, _, _ = strings.Cut(query, "#")
	q, err := url.ParseQuery(query)
	if err != nil {
		return
	}
	os := software.OS{Name: osName(q.Get("os_name")), Version: q.Get("os_version")}
	if d := q.Get("distro"); os.Name == "" && d != "" {
		os = software.OS{Name: osName(d)}
		if i := strings.LastIndexByte(d, '-'); i > 0 && i+1 < len(d) && d[i+1] >= '0' && d[i+1] <= '9' {
			os = software.OS{Name: osName(d[:i]), Version: d[i+1:]}
		}
	}
	if os.Name == "" {
		return
	}
	if s.seen == nil {
		s.seen = map[software.OS]int{}
	}
	s.seen[os]++
}

func (s *systems) os() *software.OS {
	if s.told != nil && s.told.Name != "" {
		return s.told
	}
	var best *software.OS
	for o, n := range s.seen {
		if best == nil || n > s.seen[*best] || n == s.seen[*best] && cmp.Or(cmp.Compare(o.Name, best.Name), cmp.Compare(o.Version, best.Version)) < 0 {
			best = &o
		}
	}
	return best
}

// osNames are the os-release IDs of systems some tools name otherwise.
var osNames = map[string]string{
	"redhat": "rhel", "oracle": "ol", "oraclelinux": "ol", "amazon": "amzn", "alma": "almalinux",
	"suse linux enterprise server": "sles",
}

func osName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return cmp.Or(osNames[s], s)
}
