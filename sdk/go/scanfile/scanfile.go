// Package scanfile reads the files security scanners write into what
// security-source.v1 answers: CycloneDX 1.4 to 1.7 with vulnerabilities, and
// SARIF 2.1.0, in JSON, bare or in an attestation.
//
//	file, err := scanfile.Read(body)
//	file.Scans // one for each tool, with what it found
//
// Nothing in a file is trusted: Read bounds its size and how much of it is
// looked at. Code and secrets that a file quotes are never read out of it:
// not the lines (snippets), not the messages of scanners for secrets, not
// the authors of commits.
package scanfile

import (
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/internal/envelope"
)

const (
	// MaxBytes is the largest file read, unpacked.
	MaxBytes = envelope.MaxBytes
	// maxRead is how many findings of a file are looked at.
	maxRead = 100000
	// maxParts is how many components of a CycloneDX file are.
	maxParts  = 200000
	maxNested = 20
)

var (
	// ErrTooLarge is a file over MaxBytes, or with too much in it.
	ErrTooLarge = errors.New("the file is too large")
	// ErrFormat is what is no file of a scanner that Read takes.
	ErrFormat = errors.New("not CycloneDX 1.4 to 1.7 or SARIF 2.1.0 in JSON")
	// ErrNoScan is an SBOM: it lists software, and nothing tells that
	// anyone looked for vulnerabilities in it.
	ErrNoScan = errors.New("the file lists software but has no scan results")
	// ErrNoTool is a file that doesn't name the tool that made it.
	ErrNoTool = errors.New("the file doesn't name the tool that made it")
)

// Scan is what one tool found.
type Scan struct {
	Tool    string // such as trivy
	Version string
	// Kinds is what it looked for. Empty when the file doesn't tell: a
	// SARIF file without results, of a tool that can look for several.
	Kinds    []findings.Kind
	At       time.Time // zero when the file doesn't tell
	Findings []findings.Finding
	// LeftOut is how many results aren't about security, such as a
	// linter's.
	LeftOut int
}

// File is a scanner's file.
type File struct {
	Format string // CycloneDX-1.6 or SARIF-2.1.0
	Scans  []Scan
	// Subjects are the digests of the image it is about, as sha256:<hex>,
	// when it tells.
	Subjects []string
}

// ReadFrom is Read of what r has, at most MaxBytes of it.
func ReadFrom(r io.Reader) (*File, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxBytes+1))
	if err != nil {
		return nil, err
	}
	return Read(b)
}

// Read reads a scanner's file, which can be gzipped.
func Read(b []byte) (*File, error) {
	e, err := envelope.Open(b)
	switch {
	case errors.Is(err, envelope.ErrTooLarge):
		return nil, ErrTooLarge
	case err != nil:
		return nil, ErrFormat
	}
	var is struct {
		BOMFormat   string          `json:"bomFormat"`
		SpecVersion string          `json:"specVersion"`
		Version     json.RawMessage `json:"version"`
		Runs        json.RawMessage `json:"runs"`
	}
	if json.Unmarshal(e.JSON, &is) != nil {
		return nil, ErrFormat
	}
	var f *File
	switch {
	case is.BOMFormat == "CycloneDX":
		f, err = readCycloneDX(e.JSON, is.SpecVersion)
	case is.Runs != nil && string(is.Version) == `"2.1.0"`:
		f, err = readSARIF(e.JSON)
	default:
		return nil, ErrFormat
	}
	if err != nil {
		return nil, err
	}
	if len(e.Subjects) > 0 {
		f.Subjects = e.Subjects
	}
	return f, nil
}

var (
	cveRE    = regexp.MustCompile(`^CVE-[0-9]{4}-[0-9]{4,}$`)
	publicRE = regexp.MustCompile(`^(CVE-[0-9]{4}-[0-9]{4,}|GHSA(-[23456789cfghjmpqrvwx]{4}){3})`)
	digestRE = regexp.MustCompile(`sha256:[a-f0-9]{64}`)
)

// name puts the CVE first: tools name the same vulnerability by different
// ids, and it is the one they share.
func name(f *findings.Finding, others ...string) {
	ids := append([]string{f.ID}, others...)
	for _, id := range ids {
		if cveRE.MatchString(id) {
			f.ID = id
			break
		}
	}
	for _, id := range ids {
		if id != f.ID && id != "" {
			f.Aliases = append(f.Aliases, id)
		}
	}
}

func date(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || t.Year() <= 1970 {
		return time.Time{}
	}
	return t.UTC()
}

// firstSentence is a title for a finding that has only a longer text.
func firstSentence(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if i := strings.Index(s, ". "); i > 0 {
		s = s[:i]
	}
	if len(s) > 150 {
		if i := strings.LastIndexByte(s[:150], ' '); i > 0 {
			s = s[:i] + " …"
		}
	}
	return strings.TrimSuffix(s, ".")
}
