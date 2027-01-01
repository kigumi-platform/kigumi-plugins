// Package findings lets a plugin tell which security problems a tool found
// in an image, a service or a repository (security-source.v1):
//
//	src := &findings.Source{
//		Authz:    authzClient,
//		Catalog:  catalogClient,
//		Entities: func(ctx context.Context, refs []string) (*findings.Answer, error) { ... },
//	}
//	src.Routes(mux)
//
// The manifest lists Capability in provides, and Changed in events.provides.
//
// Source checks the requests and the permission, and holds answers to the
// contract, so Images and Entities only look things up. scanfile reads the
// files of scanners into Findings.
package findings

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/internal/subjects"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
)

// Capability is the contract, and Changed its event: the problems known of
// its subject, an image or entity, changed.
const (
	Capability = "security-source.v1"
	Changed    = "security-source.findings.changed.v1"
)

// The contract's limits.
const (
	MaxSubjects = subjects.Max // images, and entities, of one query
	MaxFindings = 5000         // of one image or entity
	MaxScans    = 20           // of one image or entity
	// MaxAnswer is about how large an answer is; what doesn't fit is
	// AskAlone.
	MaxAnswer = 8 << 20

	maxKey     = 128
	maxID      = 256
	maxTitle   = 200
	maxText    = 2000
	maxReason  = 500
	maxAliases = 20
	maxScores  = 10
	maxFixes   = 20
	maxPath    = 1024
	maxMessage = 300
)

// Kind is what sort of problem a finding is.
type Kind string

// The kinds.
const (
	Vulnerability Kind = "vulnerability" // published, in software it contains
	Code          Kind = "code"          // a weakness in its own code
	Secret        Kind = "secret"        // a password, key or token in its files
	Configuration Kind = "configuration" // an unsafe setting
)

// Kinds are all of them.
var Kinds = []Kind{Vulnerability, Code, Secret, Configuration}

// Severity is how bad a tool rates a finding.
type Severity string

// The severities.
const (
	Critical Severity = "critical"
	High     Severity = "high"
	Medium   Severity = "medium"
	Low      Severity = "low"
	Unknown  Severity = "unknown" // the tool doesn't rate it
)

// Severities are all of them, the worst first. Unknown is before Low: it
// may be anything.
var Severities = []Severity{Critical, High, Medium, Unknown, Low}

func (s Severity) rank() int {
	if i := slices.Index(Severities, s); i >= 0 {
		return i
	}
	return slices.Index(Severities, Unknown)
}

// Worse says whether s is worse than other.
func (s Severity) Worse(other Severity) bool { return s.rank() < other.rank() }

// Scored is the severity of a CVSS score, by CVSS 3's and 4's own scale.
func Scored(score float64) Severity {
	switch {
	case score >= 9:
		return Critical
	case score >= 7:
		return High
	case score >= 4:
		return Medium
	case score > 0:
		return Low
	}
	return Unknown
}

// Reason is why an image's or entity's problems can't be told.
type Reason string

// The reasons.
const (
	NotScanned  Reason = "not_scanned" // looked, and there is no scan
	Pending     Reason = "pending"     // still looking; Changed follows
	NotFound    Reason = "not_found"   // the tool doesn't have it any more
	Refused     Reason = "refused"     // the tool doesn't let the plugin read it
	Unreadable  Reason = "unreadable"  // too large, or in a format it doesn't take
	Unavailable Reason = "unavailable" // the tool is away
	AskAlone    Reason = "ask_alone"   // no room in this answer
)

// Reasons are all of them, with what people read when a plugin gives no
// message of its own.
var Reasons = map[Reason]string{
	NotScanned:  "It hasn't been scanned.",
	Pending:     "Its scan is being looked up.",
	NotFound:    "The tool doesn't have it any more.",
	Refused:     "kigumi doesn't have access to it.",
	Unreadable:  "Its scan can't be read.",
	Unavailable: "Its scan can't be looked up right now.",
	AskAlone:    "It has too many problems to answer together with others.",
}

// Scan is one look of a tool. One without findings tells that there are
// none of its Kinds.
type Scan struct {
	ID          string    `json:"id"` // names it within the item
	Tool        string    `json:"tool"`
	ToolVersion string    `json:"toolVersion,omitempty"`
	Kinds       []Kind    `json:"kinds"`
	ObservedAt  time.Time `json:"observedAt"`
	Platform    string    `json:"platform,omitempty"`
	Version     string    `json:"version,omitempty"` // of the entity
	// Path is the only folder of the Repository it looked at, "" for all.
	Path string `json:"path,omitempty"`
	URL  string `json:"url,omitempty"`
	// SentBy is who sent it to the provider, a full ref; "" when the
	// provider read it itself.
	SentBy string `json:"sentBy,omitempty"`
}

// Score is a CVSS score.
type Score struct {
	Source string  `json:"source,omitempty"` // who rated it, such as nvd
	Method string  `json:"method"`           // CVSSv2, CVSSv3, CVSSv31 or CVSSv4
	Score  float64 `json:"score"`
	Vector string  `json:"vector,omitempty"`
}

// Whether a version fixes a vulnerability, "" when the tool doesn't tell.
const (
	FixAvailable = "available"
	FixNone      = "none"
	FixWont      = "wontFix"
)

// Package is the software a vulnerability is in.
type Package struct {
	Name    string   `json:"name"`
	Version string   `json:"version,omitempty"`
	Purl    string   `json:"purl,omitempty"`
	Fix     string   `json:"fix,omitempty"`
	FixedIn []string `json:"fixedIn,omitempty"`
}

// Location is a place in the repository or image.
type Location struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

// What somebody decided about a finding in the tool.
const (
	Accepted      = "accepted"
	FalsePositive = "falsePositive"
	NotAffected   = "notAffected"
	Fixed         = "fixed"
)

// Decision is one of those.
type Decision struct {
	State  string    `json:"state"`
	Reason string    `json:"reason,omitempty"`
	By     string    `json:"by,omitempty"`
	At     time.Time `json:"at,omitzero"`
}

// Finding is one problem. It never holds code or a secret: tell the rule
// and where it is.
type Finding struct {
	Key         string    `json:"key"`  // the same from scan to scan; Tidy makes one when it is ""
	Scan        string    `json:"scan"` // the Scan's ID
	Kind        Kind      `json:"kind"`
	ID          string    `json:"id"` // a CVE when it has one, or the tool's rule
	Aliases     []string  `json:"aliases,omitempty"`
	Title       string    `json:"title"`
	Description string    `json:"description,omitempty"`
	Severity    Severity  `json:"severity"`
	Scores      []Score   `json:"scores,omitempty"`
	Package     *Package  `json:"package,omitempty"`
	Location    *Location `json:"location,omitempty"`
	Decision    *Decision `json:"decision,omitempty"`
	URL         string    `json:"url,omitempty"`
}

// Item is what is known of one image or entity.
type Item struct {
	Image     string    `json:"image,omitempty"`  // as asked, else
	Entity    string    `json:"entity,omitempty"` // this
	Scans     []Scan    `json:"scans"`
	Findings  []Finding `json:"findings"`
	Truncated bool      `json:"truncated,omitempty"`
}

// Failure is an image or entity whose problems can't be told now. People
// see Message: no secrets, addresses or errors as they came.
type Failure struct {
	Image   string `json:"image,omitempty"`
	Entity  string `json:"entity,omitempty"`
	Reason  Reason `json:"reason"`
	Message string `json:"message"`
}

// Answer is what a provider knows. What isn't its own is in neither list.
type Answer struct {
	Items    []Item    `json:"items"`
	Failures []Failure `json:"failures,omitempty"`
}

// Source serves security-source.v1.
type Source struct {
	Authz *authz.Client
	// Images looks up images, each by its digest. Nil when the plugin knows
	// none. An error says that nothing can be answered now.
	Images func(ctx context.Context, images []string) (*Answer, error)
	// Entities looks up entities, and Catalog reads them as the caller. Nil
	// when the plugin knows none.
	Entities func(ctx context.Context, refs []string) (*Answer, error)
	Catalog  *catalog.Client
	// Webhook takes the webhook of the tool in the path value "tool", once
	// it checked its secret. Nil when the plugin's tools send none: 404.
	Webhook http.HandlerFunc
}

// Routes serves the capability on mux, behind the plugin's token check.
func (s *Source) Routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /_kigumi/cap/"+Capability+"/findings/query", s.query)
	hook := s.Webhook
	if hook == nil {
		hook = func(w http.ResponseWriter, _ *http.Request) {
			subjects.WriteError(w, http.StatusNotFound, "not_found", "this plugin takes no webhooks")
		}
	}
	mux.HandleFunc("POST /_kigumi/cap/"+Capability+"/tools/{tool}/hooks", hook)
}

func (s *Source) query(w http.ResponseWriter, r *http.Request) {
	q, ok := subjects.Guard{
		Authz: s.Authz, Catalog: s.Catalog, What: "these security problems",
		Image: permissions.SecuritySourceImageRead, Entity: permissions.SecuritySourceFindingRead,
	}.Read(w, r)
	if !ok {
		return
	}
	out := &Answer{Items: []Item{}}
	for _, part := range []struct {
		asked []string
		read  func(context.Context, []string) (*Answer, error)
		of    func(image, entity *string) string // the subject, and only it
	}{
		{q.Images, s.Images, func(image, entity *string) string { *entity = ""; return *image }},
		{q.Entities, s.Entities, func(image, entity *string) string { *image = ""; return *entity }},
	} {
		if len(part.asked) == 0 || part.read == nil {
			continue
		}
		ans, err := part.read(r.Context(), slices.Clone(part.asked))
		if err != nil {
			slog.WarnContext(r.Context(), "can't look up security problems", "err", err)
			subjects.WriteError(w, http.StatusServiceUnavailable, "source_unavailable", "security problems can't be looked up right now")
			return
		}
		if ans != nil {
			out.add(r.Context(), ans, part.asked, part.of)
		}
	}
	write(w, out)
}

// add adds what of ans was asked, each once, as the contract takes it.
func (out *Answer) add(ctx context.Context, ans *Answer, asked []string, of func(image, entity *string) string) {
	left := map[string]bool{}
	for _, a := range asked {
		left[a] = true
	}
	for _, it := range ans.Items {
		k := of(&it.Image, &it.Entity)
		if !left[k] {
			continue
		}
		delete(left, k)
		if it.Tidy(); len(it.Scans) == 0 {
			// Findings of no scan would be shown as if all were known.
			slog.ErrorContext(ctx, "leaving out security problems without a scan", "of", k)
			out.Failures = append(out.Failures, Failure{Image: it.Image, Entity: it.Entity, Reason: NotScanned, Message: Reasons[NotScanned]})
			continue
		}
		out.Items = append(out.Items, it)
	}
	for _, f := range ans.Failures {
		k := of(&f.Image, &f.Entity)
		if !left[k] {
			continue
		}
		delete(left, k)
		if _, ok := Reasons[f.Reason]; !ok {
			f.Reason = Unavailable
		}
		f.Message = subjects.Clip(cmp.Or(subjects.Clip(f.Message, maxMessage), Reasons[f.Reason]), maxMessage)
		out.Failures = append(out.Failures, f)
	}
}

// Tidy makes it what the contract takes: scans and findings each once, no
// longer than allowed, the worst findings first. Findings of a scan that
// isn't there are left out.
func (it *Item) Tidy() {
	scans, known := make([]Scan, 0, len(it.Scans)), map[string]bool{}
	for _, s := range it.Scans {
		s.ID, s.Tool = subjects.Clip(s.ID, maxKey), subjects.Clip(s.Tool, 200)
		s.Kinds = slices.DeleteFunc(slices.Clone(s.Kinds), func(k Kind) bool { return !slices.Contains(Kinds, k) })
		slices.Sort(s.Kinds)
		s.Kinds = slices.Compact(s.Kinds)
		if s.ID == "" || s.Tool == "" || len(s.Kinds) == 0 || s.ObservedAt.IsZero() || known[s.ID] || len(scans) == MaxScans {
			continue
		}
		s.ToolVersion, s.Platform, s.Version = subjects.Clip(s.ToolVersion, 64), subjects.Clip(s.Platform, 64), subjects.Clip(s.Version, 256)
		s.URL, s.SentBy, s.ObservedAt = subjects.Link(s.URL), subjects.Clip(s.SentBy, 512), s.ObservedAt.UTC()
		if s.Path != "" {
			if s.Path = Path(s.Path); s.Path == "" {
				continue // of an unknown part: it would seem to be of all
			}
		}
		known[s.ID] = true
		scans = append(scans, s)
	}
	it.Scans = scans
	seen := make(map[string]bool, len(it.Findings))
	out := make([]Finding, 0, len(it.Findings))
	for _, f := range it.Findings {
		f.Scan = subjects.Clip(f.Scan, maxKey)
		if !known[f.Scan] || !f.tidy() || seen[f.Key] {
			continue
		}
		seen[f.Key] = true
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(a.Severity.rank(), b.Severity.rank()), cmp.Compare(a.ID, b.ID), cmp.Compare(a.Key, b.Key))
	})
	if len(out) > MaxFindings {
		out, it.Truncated = out[:MaxFindings], true
	}
	it.Findings = out
}

func (f *Finding) tidy() bool {
	f.ID = subjects.Clip(f.ID, maxID)
	if f.ID == "" || !slices.Contains(Kinds, f.Kind) {
		return false
	}
	if !slices.Contains(Severities, f.Severity) {
		f.Severity = Unknown
	}
	f.Title = cmp.Or(subjects.Clip(oneLine(f.Title), maxTitle), f.ID)
	f.Description, f.URL = subjects.Clip(f.Description, maxText), subjects.Link(f.URL)
	aliases := []string{}
	for _, a := range f.Aliases {
		if a = strings.TrimSpace(a); a != "" && a != f.ID && len(a) <= maxID && !slices.Contains(aliases, a) {
			aliases = append(aliases, a)
		}
	}
	f.Aliases = aliases[:min(len(aliases), maxAliases)]
	f.Scores = slices.DeleteFunc(slices.Clone(f.Scores), func(s Score) bool {
		return !strings.HasPrefix(s.Method, "CVSSv") || !(s.Score >= 0 && s.Score <= 10) || math.IsNaN(s.Score) || len(s.Vector) > 256
	})
	f.Scores = f.Scores[:min(len(f.Scores), maxScores)]
	for i := range f.Scores {
		f.Scores[i].Source = subjects.Clip(f.Scores[i].Source, 64)
	}
	if p := f.Package; p != nil {
		c := *p
		if c.Name = subjects.Clip(c.Name, 512); c.Name == "" {
			f.Package = nil
		} else {
			c.Version = subjects.Clip(c.Version, 256)
			if len(c.Purl) > 2048 || !strings.HasPrefix(c.Purl, "pkg:") {
				c.Purl = ""
			}
			fixes := []string{}
			for _, v := range c.FixedIn {
				if v = strings.TrimSpace(v); v != "" && len(v) <= 256 && !slices.Contains(fixes, v) && len(fixes) < maxFixes {
					fixes = append(fixes, v)
				}
			}
			switch c.FixedIn = fixes; {
			case len(fixes) > 0:
				c.Fix = FixAvailable
			case c.Fix != FixAvailable && c.Fix != FixNone && c.Fix != FixWont:
				c.Fix = ""
			}
			f.Package = &c
		}
	}
	if l := f.Location; l != nil {
		c := Location{Path: Path(l.Path), Line: max(l.Line, 0)}
		if f.Location = &c; c.Path == "" {
			f.Location = nil
		}
	}
	if d := f.Decision; d != nil {
		c := *d
		c.Reason, c.By = subjects.Clip(c.Reason, maxReason), subjects.Clip(c.By, maxID)
		if f.Decision = &c; !slices.Contains([]string{Accepted, FalsePositive, NotAffected, Fixed}, c.State) {
			f.Decision = nil
		}
	}
	if f.Key == "" {
		f.Key = f.key()
	}
	if len(f.Key) > maxKey {
		f.Key = Key(f.Key)
	}
	return true
}

// key is what the finding is: the problem, and where. A version isn't part
// of it, so an update that doesn't fix the problem isn't a new one.
func (f *Finding) key() string {
	parts := []string{f.Scan, string(f.Kind), f.ID}
	if f.Package != nil {
		purl, _, _ := strings.Cut(f.Package.Purl, "?")
		if at := strings.LastIndexByte(purl, '@'); at > strings.LastIndexByte(purl, '/') {
			purl = purl[:at]
		}
		parts = append(parts, cmp.Or(purl, f.Package.Name))
	}
	if f.Location != nil {
		parts = append(parts, f.Location.Path)
		if f.Package == nil {
			parts = append(parts, strconv.Itoa(f.Location.Line))
		}
	}
	return Key(parts...)
}

// Key makes a key of the parts that tell a finding from others.
func Key(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// Path is p as a location has it: from the root, with /, without . or ..;
// "" when it leads outside.
func Path(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(strings.ToValidUTF8(p, "")), `\`, "/")
	p = strings.TrimLeft(p, "/")
	if p == "" {
		return ""
	}
	if p = path.Clean(p); p == "." || p == ".." || strings.HasPrefix(p, "../") || len(p) > maxPath {
		return ""
	}
	return p
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// write answers out, moving what it has no room for to failures.
func write(w http.ResponseWriter, out *Answer) {
	items, size := []json.RawMessage{}, 0
	for _, it := range out.Items {
		b, err := json.Marshal(it)
		if err != nil || len(items) > 0 && size+len(b) > MaxAnswer {
			out.Failures = append(out.Failures, Failure{Image: it.Image, Entity: it.Entity, Reason: AskAlone, Message: Reasons[AskAlone]})
			continue
		}
		items, size = append(items, b), size+len(b)
	}
	ans := map[string]any{"items": items}
	if len(out.Failures) > 0 {
		ans["failures"] = out.Failures
	}
	subjects.WriteJSON(w, http.StatusOK, ans)
}
