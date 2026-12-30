package sbom

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
)

var update = flag.Bool("update", false, "write testdata/want.json")

// summary is what the test holds of a real SBOM.
type summary struct {
	Format, Tool, Created, OS string
	Parts, Subjects           int
	Main                      []string // parts of no distribution's package, a few
}

func unpack(t testing.TB, file string) []byte {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRealSBOMs(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.json.gz")
	if len(files) < 20 {
		t.Fatalf("%d SBOMs", len(files))
	}
	got := map[string]summary{}
	for _, f := range files {
		doc, err := Read(unpack(t, f))
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		c := software.Contents{Software: doc.Software}
		c.Tidy()
		s := summary{Format: doc.Format, Tool: doc.Tool, Created: doc.Created.Format("2006-01-02"), Parts: len(c.Software), Subjects: len(doc.Subjects)}
		if doc.OS != nil {
			s.OS = doc.OS.Name + " " + doc.OS.Version
		}
		for _, p := range c.Software {
			if strings.HasPrefix(p.Purl, "pkg:generic/") || strings.HasPrefix(p.Purl, "pkg:golang/stdlib") || strings.Contains(p.Name, "gosu") {
				s.Main = append(s.Main, fmt.Sprint(p.Name, " ", p.Version, " ", p.Locations))
			}
		}
		got[strings.TrimSuffix(filepath.Base(f), ".json.gz")] = s
	}
	b, _ := json.MarshalIndent(got, "", "  ")
	b = append(b, '\n')
	if *update {
		if err := os.WriteFile("testdata/want.json", b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if want, err := os.ReadFile("testdata/want.json"); err != nil || !bytes.Equal(b, want) {
		t.Errorf("found something else than testdata/want.json (%v):\n%s", err, b)
	}
}

const (
	bare = `{"spdxVersion": "SPDX-2.3", "creationInfo": {"created": "2026-01-02T03:04:05Z", "creators": ["Tool: syft-v1.58.0"]},
		"packages": [{"name": "openssl", "versionInfo": "3.0.17", "externalRefs": [{"referenceType": "purl", "referenceLocator": "pkg:apk/alpine/openssl@3.0.17?distro=alpine-3.23.1"}]},
			{"name": "x", "versionInfo": "NOASSERTION"}]}`
	cyclone = `{"bomFormat": "CycloneDX", "specVersion": "1.6", "metadata": {"timestamp": "2026-01-02T03:04:05Z", "tools": [{"name": "trivy", "version": "v0.77.0"}]},
		"components": [{"type": "operating-system", "name": "redhat", "version": "9.4"}, {"type": "file", "name": "/etc/passwd"},
			{"type": "library", "group": "@acme", "name": "a", "version": "1", "components": [{"type": "library", "name": "b", "version": "2"}]}]}`
)

func statement(predicateType, predicate string) string {
	return `{"_type": "https://in-toto.io/Statement/v1", "predicateType": "` + predicateType + `", "subject": [{"digest": {"sha256": "abc"}}], "predicate": ` + predicate + `}`
}

func envelope(s string) string {
	return `{"payloadType": "application/vnd.in-toto+json", "payload": "` + base64.StdEncoding.EncodeToString([]byte(s)) + `", "signatures": [{"sig": "x"}]}`
}

func bundle(s string) string {
	return `{"mediaType": "application/vnd.dev.sigstore.bundle.v0.3+json", "dsseEnvelope": ` + envelope(s) + `}`
}

func TestEnvelopes(t *testing.T) {
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	w.Write([]byte(bare))
	w.Close()
	signed := statement("https://spdx.dev/Document/v2.3", bare)
	for name, c := range map[string]struct {
		in       string
		subjects int
	}{
		"bare": {bare, 0}, "gzipped": {z.String(), 0}, "in-toto": {signed, 1}, "dsse": {envelope(signed), 1}, "bundle": {bundle(signed), 1},
	} {
		doc, err := Read([]byte(c.in))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(doc.Software) != 2 || doc.Software[0].Version != "3.0.17" || doc.Software[1].Version != "" || doc.Tool != "syft 1.58.0" ||
			*doc.OS != (software.OS{Name: "alpine", Version: "3.23.1"}) || len(doc.Subjects) != c.subjects || doc.Created.Year() != 2026 {
			t.Errorf("%s: %+v, OS %v", name, doc, doc.OS)
		}
	}
	doc, err := Read([]byte(bundle(statement("https://cyclonedx.org/bom", cyclone))))
	if err != nil || *doc.OS != (software.OS{Name: "rhel", Version: "9.4"}) || len(doc.Software) != 2 || doc.Software[0].Name != "@acme/a" || doc.Tool != "trivy 0.77.0" {
		t.Errorf("CycloneDX: %+v, %v", doc, err)
	}
}

func TestRefused(t *testing.T) {
	deep := strings.Repeat(`{"name": "x", "components": [`, 30) + strings.Repeat("]}", 30)
	loop := bare
	for range maxWraps {
		loop = envelope(loop)
	}
	for name, in := range map[string]string{
		"empty": "", "text": "SPDXVersion: SPDX-2.3", "other JSON": `{"a": 1}`, "null": "null", "list": "[]",
		"SPDX 3":          `{"spdxVersion": "SPDX-3.0"}`,
		"CycloneDX 1.2":   `{"bomFormat": "CycloneDX", "specVersion": "1.2"}`,
		"provenance":      statement("https://slsa.dev/provenance/v1", `{}`),
		"text in in-toto": statement("https://spdx.dev/Document", `"SPDXVersion: SPDX-2.3"`),
		"too deep":        `{"bomFormat": "CycloneDX", "specVersion": "1.6", "components": [` + deep + `]}`,
		"many envelopes":  loop,
		"broken gzip":     "\x1f\x8b\x00\x00",
	} {
		if doc, err := Read([]byte(in)); !errors.Is(err, ErrFormat) {
			t.Errorf("%s: %+v, %v", name, doc, err)
		}
	}
	// Small packed, too large unpacked.
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	for range MaxBytes>>20 + 1 {
		w.Write(bytes.Repeat([]byte(" "), 1<<20))
	}
	w.Close()
	if _, err := Read(z.Bytes()); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a gzip bomb: %v", err)
	}
	if _, err := ReadFrom(io.LimitReader(zeros{}, MaxBytes+10)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("too large: %v", err)
	}
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) { clear(b); return len(b), nil }

// Whatever is read, it is no more than the contract takes.
func FuzzRead(f *testing.F) {
	for _, s := range []string{bare, cyclone, statement("https://spdx.dev/Document", bare), envelope(statement("https://cyclonedx.org/bom", cyclone)), bundle(bare)} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		doc, err := Read(b)
		if err != nil {
			return
		}
		c := software.Contents{Software: doc.Software, OS: doc.OS, Tool: doc.Tool}
		c.Tidy()
		if len(c.Software) > software.MaxParts || len(c.Tool) > 200 {
			t.Error("more than the contract takes")
		}
		for _, p := range c.Software {
			if p.Name == "" || len(p.Name) > 512 || len(p.Version) > 256 || len(p.Purl) > 2048 || len(p.Locations) > software.MaxLocations {
				t.Errorf("%+v", p)
			}
		}
		if _, err := json.Marshal(c); err != nil {
			t.Error(err)
		}
	})
}
