package sdk_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/catalog"
)

// The docs of how plugins and their kinds fit together are made from what
// the plugins declare. go test -run TestPluginDocs -update writes them.
var updateDocs = flag.Bool("update", false, "write the docs made from the plugins' manifests and schemas")

const (
	root           = "../../"
	contractsGuide = root + "guides/contracts.md"
	kindsPage      = root + "catalog/docs/kinds.md"
)

type pluginManifest struct {
	Name     string   `json:"name"`
	Provides []string `json:"provides"`
	Requires []string `json:"requires"`
	Optional []string `json:"optional"`
}

func (m pluginManifest) uses(c string) bool {
	return slices.Contains(m.Requires, c) || slices.Contains(m.Optional, c)
}

// manifests asks every plugin for its manifest, as kigumi validate does.
var manifests = sync.OnceValues(func() ([]pluginManifest, error) {
	mains, err := filepath.Glob(root + "*/main.go")
	if err != nil || len(mains) == 0 {
		return nil, fmt.Errorf("found no plugins: %v", err)
	}
	out, errs := make([]pluginManifest, len(mains)), make([]error, len(mains))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i, m := range mains {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			cmd := exec.Command("go", "run", ".", "--manifest")
			cmd.Dir = filepath.Dir(m)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			b, err := cmd.Output()
			if err == nil {
				err = json.Unmarshal(b, &out[i])
			}
			if err != nil {
				errs[i] = fmt.Errorf("%s --manifest: %v\n%s", cmd.Dir, err, stderr.String())
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
})

func readManifests(t *testing.T) []pluginManifest {
	t.Helper()
	ms, err := manifests()
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

// diagram is a Mermaid flowchart in the colours of kigumi's docs/STYLE.md.
type diagram struct {
	nodes, edges []string
	classes      []string
}

var classDefs = []struct{ name, def string }{
	{"user", "fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px"},
	{"core", "fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px"},
	{"signin", "fill:#db27771f,stroke:#db2777,stroke-width:1.5px"},
	{"plugin", "fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px"},
	{"data", "fill:#64748b1f,stroke:#64748b,stroke-width:1.5px"},
	{"ext", "fill:#64748b14,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3"},
}

func (d *diagram) node(id, label, class string) {
	n := fmt.Sprintf("    %s(\"%s\"):::%s", id, label, class)
	if !slices.Contains(d.nodes, n) {
		d.nodes = append(d.nodes, n)
	}
	if !slices.Contains(d.classes, class) {
		d.classes = append(d.classes, class)
	}
}

func (d *diagram) edge(from, label, to string) {
	d.edges = append(d.edges, fmt.Sprintf("    %s -- \"%s\" --> %s", from, label, to))
}

func (d *diagram) String() string {
	var b strings.Builder
	b.WriteString("```mermaid\nflowchart TB\n" + strings.Join(d.nodes, "\n") + "\n\n" + strings.Join(d.edges, "\n") + "\n\n")
	for _, c := range classDefs {
		if slices.Contains(d.classes, c.name) {
			fmt.Fprintf(&b, "    classDef %s %s\n", c.name, c.def)
		}
	}
	return b.String() + "```\n"
}

// everyones are the contracts most plugins use: a picture of who does
// would be a picture of every plugin, so they are only in the tables.
var everyones = []string{"catalog.v1", "permission.v1"}

var areaTitles = map[string]string{
	"access":        "Sign-in and access",
	"catalog":       "Catalog",
	"delivery":      "Workflows and delivery",
	"secrets":       "Secrets",
	"docs":          "Docs",
	"notifications": "Notifications and calendar",
	"ui":            "User interface",
	"audit":         "Audit",
}

// contractsPage is guides/contracts.md: for each area, a picture and a
// table of which plugins provide each contract and which call it.
func contractsPage(t *testing.T) string {
	t.Helper()
	ms := readManifests(t)
	var b strings.Builder
	b.WriteString("<!-- Made from the plugins' manifests by `go test -run TestPluginDocs -update` in sdk/go/. Edit those, not this file. -->\n\n" +
		"# How plugins connect\n\n" +
		"Plugins never call each other directly. One plugin **provides** a contract, others **use** it, and kigumi core passes the calls on. So you can swap a plugin for any other that provides the same contract.\n\n" +
		"An arrow goes from what uses a contract to the plugins that provide it. Most plugins also use `catalog.v1` and `permission.v1`, which the pictures leave out. [Contracts](../../kigumi/docs/plugins/contracts.md) in core's docs says what each is for.\n\n" +
		"Looking for one plugin? See [each plugin's contracts](#each-plugins-contracts).\n")
	link := func(names []string) string {
		var out []string
		for _, n := range names {
			out = append(out, fmt.Sprintf("[%s](../%s/README.md)", n, n))
		}
		return strings.Join(out, ", ")
	}
	for _, area := range spec.Areas {
		if areaTitles[area] == "" {
			t.Errorf("areaTitles has no %s", area)
		}
		var links []contractLink
		var rows strings.Builder
		for _, c := range spec.Contracts() {
			if c.Area != area {
				continue
			}
			var providers, users []string
			for _, m := range ms {
				if slices.Contains(m.Provides, c.Name) {
					providers = append(providers, m.Name)
				}
				if m.uses(c.Name) {
					users = append(users, m.Name)
				}
			}
			if len(providers) == 0 {
				// Core's contracts land before the plugins for them.
				if len(users) > 0 && !slices.Contains(everyones, c.Name) {
					t.Errorf("%s use %s, which no plugin provides", strings.Join(users, ", "), c.Name)
				}
				continue
			}
			by := link(users)
			if c.Browser {
				by = strings.TrimPrefix(by+", pages and API clients", ", ")
			}
			switch {
			case slices.Contains(everyones, c.Name):
				by = "Core and most plugins"
			case len(users) == 0 && c.Browser:
				by = "Pages and API clients"
				links = append(links, contractLink{[]string{browserBox}, []string{c.Name}, providers})
			case len(users) == 0:
				by = "Core"
				links = append(links, contractLink{[]string{coreBox}, []string{c.Name}, providers})
			case len(users) <= 3:
				for _, u := range users {
					links = append(links, contractLink{[]string{u}, []string{c.Name}, providers})
				}
			default:
				links = append(links, contractLink{users, []string{c.Name}, providers})
			}
			fmt.Fprintf(&rows, "| `%s` | %s | %s |\n", c.Name, link(providers), by)
		}
		fmt.Fprintf(&b, "\n## %s\n\n%s\n| Contract | Provided by | Used by |\n|---|---|---|\n%s", areaTitles[area], drawLinks(links), rows.String())
	}
	b.WriteString("\n## Each plugin's contracts\n\n" +
		"What each plugin gives and takes. It is degraded without what it **needs**. What it **can use** adds to what it does, when a plugin for it is there.\n\n" +
		"| Plugin | Provides | Needs | Can use |\n|---|---|---|---|\n")
	codes := func(names []string) string {
		if len(names) == 0 {
			return "—"
		}
		names = slices.Sorted(slices.Values(names))
		return "`" + strings.Join(names, "`, `") + "`"
	}
	for _, m := range ms {
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", link([]string{m.Name}), codes(m.Provides), codes(m.Requires), codes(m.Optional))
	}
	return b.String()
}

// A plugin that only connects a tool to one contract is named after both,
// <capability>-<tool>. So one with such a name provides the contract, and
// others can be found by it. AGENTS.md has the rule.
func TestPluginNames(t *testing.T) {
	// The channels of notify.v1 are of its own contract for them.
	of := map[string]string{"notify": "notify-channel.v1"}
	for _, m := range readManifests(t) {
		for i := range m.Name {
			if m.Name[i] != '-' {
				continue
			}
			c := cmp.Or(of[m.Name[:i]], m.Name[:i]+".v1")
			if !slices.ContainsFunc(spec.Contracts(), func(k spec.Contract) bool { return k.Name == c }) || slices.Contains(everyones, c) {
				continue
			}
			if !slices.Contains(m.Provides, c) {
				t.Errorf("%s is named as a plugin for %s, which it doesn't provide", m.Name, c)
			}
		}
	}
}

// A contractLink is an arrow of the guide: who uses contracts, and who
// provides them.
type contractLink struct{ from, contracts, to []string }

const (
	browserBox = "Browser,<br/>API clients"
	coreBox    = "kigumi core"
)

// drawLinks draws arrows so that they fit a page: those between the same
// boxes are one, and so are a plugin's arrows to plugins that have no other.
// More than four are split over two pictures.
func drawLinks(links []contractLink) string {
	var merged []contractLink
	for _, l := range links {
		if i := slices.IndexFunc(merged, func(m contractLink) bool {
			return slices.Equal(m.from, l.from) && slices.Equal(m.to, l.to)
		}); i >= 0 {
			merged[i].contracts = append(slices.Clone(merged[i].contracts), l.contracts...)
			continue
		}
		merged = append(merged, l)
	}
	times := map[string]int{}
	for _, l := range merged {
		for _, n := range slices.Concat(l.from, l.to) {
			times[n]++
		}
	}
	leaf := func(l contractLink) bool {
		return len(l.contracts) == 1 && len(l.to) == 1 && times[l.to[0]] == 1
	}
	var out []contractLink
	for _, l := range merged {
		if i := slices.IndexFunc(out, func(m contractLink) bool {
			return len(m.contracts) == len(m.to) && times[m.to[0]] == 1 && slices.Equal(m.from, l.from)
		}); i >= 0 && leaf(l) {
			out[i].contracts = append(slices.Clone(out[i].contracts), l.contracts...)
			out[i].to = append(slices.Clone(out[i].to), l.to...)
			continue
		}
		out = append(out, l)
	}
	size := len(out)
	if size > 4 {
		size = (size + 1) / 2
	}
	var pictures []string
	for part := range slices.Chunk(out, size) {
		var d diagram
		box := func(names []string) string {
			switch names[0] {
			case browserBox:
				d.node("browser", "<b>"+browserBox+"</b>", "user")
				return "browser"
			case coreBox:
				d.node("core", "<b>"+coreBox+"</b>", "core")
				return "core"
			}
			id := "p_" + strings.ReplaceAll(strings.Join(names, "_"), "-", "_")
			d.node(id, boxOf(names), "plugin")
			return id
		}
		for _, l := range part {
			from := box(l.from)
			d.edge(from, strings.Join(l.contracts, "<br/>"), box(l.to))
		}
		pictures = append(pictures, d.String())
	}
	return strings.Join(pictures, "\n")
}

// boxOf is a box's text: one plugin in bold, or a list of several.
func boxOf(names []string) string {
	if len(names) == 1 {
		return "<b>" + names[0] + "</b>"
	}
	return strings.Join(names, "<br/>")
}

// A pluginKind is a kind a plugin adds, from its schemas/.
type pluginKind struct {
	catalog.Kind
	plugin string
}

// kindDocs are the pages with each plugin's kinds, by plugin. A plugin with
// a schema needs one; made says that the page has a generated picture.
var kindDocs = map[string]struct {
	page string
	made bool
}{
	"catalog-defaults":   {"catalog-defaults/README.md", false},   // only an owner
	"catalog-validation": {"catalog-validation/README.md", false}, // only an owner
	"end-of-life":        {"end-of-life/README.md", false},        // only an owner
	"event-intake":       {"event-intake/docs/incoming-webhooks.md", true},
	"notifications":      {"notifications/docs/routing.md", true},
	"notify-webhook":     {"notify-webhook/README.md", true},
	"permission-rbac":    {"permission-rbac/docs/policies.md", true},
	"scorecards":         {"scorecards/README.md", true},
	"security":           {"security/README.md", true},
}

func pluginKinds(t *testing.T) []pluginKind {
	t.Helper()
	files, err := filepath.Glob(root + "*/schemas/*.yml")
	if err != nil || len(files) == 0 {
		t.Fatalf("found no kind schemas: %v", err)
	}
	var out []pluginKind
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		k, err := catalog.ParseKind(b)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		out = append(out, pluginKind{k, filepath.Base(filepath.Dir(filepath.Dir(f)))})
	}
	return out
}

// kindClasses colour the built-in kinds a plugin's kinds name, as core's
// How kinds connect does.
var kindClasses = map[string]string{"Group": "core", "User": "user", "ServiceAccount": "signin", "Schedule": "data",
	"Component": "plugin", "Instance": "plugin", "Resource": "data", "Repository": "ext"}

// kindsDiagram draws the relations of kinds, some of all.
func kindsDiagram(t *testing.T, all, kinds []pluginKind) string {
	t.Helper()
	title := map[string]string{} // kind ref to its name
	class := map[string]string{}
	for _, k := range catalog.Kinds {
		title[strings.ToLower(k)] = k
		class[strings.ToLower(k)] = kindClasses[k]
	}
	for _, k := range all {
		title[k.Ref()], class[k.Ref()] = k.Name, "plugin"
	}
	id := func(ref string) string { return strings.NewReplacer(".", "_", "-", "_").Replace(ref) }
	var d diagram
	for _, k := range kinds {
		var targets []string
		labels := map[string][]string{}
		for _, f := range k.Fields {
			if f.Relation == "" {
				continue
			}
			for _, to := range f.Allowed {
				if !slices.Contains(targets, to) {
					targets = append(targets, to)
				}
				if !slices.Contains(labels[to], f.Relation) {
					labels[to] = append(labels[to], f.Relation)
				}
			}
		}
		if len(targets) == 0 {
			continue
		}
		d.node(id(k.Ref()), "<b>"+k.Name+"</b>", "plugin")
		for _, to := range targets {
			if title[to] == "" || class[to] == "" {
				t.Fatalf("%s names %s: give it a colour in kindClasses", k.Name, to)
			}
			d.node(id(to), "<b>"+title[to]+"</b>", class[to])
			d.edge(id(k.Ref()), strings.Join(labels[to], "<br/>"), id(to))
		}
	}
	return d.String()
}

func relationsOf(k pluginKind) string {
	var out []string
	for _, f := range k.Fields {
		if r := "`" + f.Relation + "`"; f.Relation != "" && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return "None"
	}
	return strings.Join(out, ", ")
}

const madeNote = "Made from the schemas by `go test -run TestPluginDocs -update` in sdk/go/. Edit those, not this part."

// replaceMade puts text between a page's kinds markers.
func replaceMade(t *testing.T, page, text string) (old, made string) {
	t.Helper()
	b, err := os.ReadFile(page)
	if err != nil {
		t.Fatal(err)
	}
	const begin, end = "<!-- kinds: " + madeNote + " -->\n", "<!-- /kinds -->"
	head, rest, ok := strings.Cut(string(b), begin)
	_, tail, ok2 := strings.Cut(rest, end)
	if !ok || !ok2 {
		t.Fatalf("%s has no part between %q and %q", page, strings.TrimSpace(begin), end)
	}
	return string(b), head + begin + "\n" + text + "\n" + end + tail
}

// TestPluginDocs checks that the docs made from the plugins' manifests and
// kind schemas are what those say, so a plugin that provides or uses
// another contract, or a kind with another relation, is not added without
// them.
func TestPluginDocs(t *testing.T) {
	want := map[string]string{contractsGuide: contractsPage(t)}

	kinds := pluginKinds(t)
	byPlugin := map[string][]pluginKind{}
	table := "| Kind | Plugin | Group | Relations |\n|---|---|---|---|\n"
	for _, k := range kinds {
		doc, ok := kindDocs[k.plugin]
		if !ok {
			t.Errorf("%s has the kind %s: add its page to kindDocs", k.plugin, k.Name)
			continue
		}
		byPlugin[k.plugin] = append(byPlugin[k.plugin], k)
		table += fmt.Sprintf("| %s | [%s](../../%s) | `%s` | %s |\n", k.Name, k.plugin, doc.page, k.Group, relationsOf(k))
		if !doc.made && slices.ContainsFunc(k.Fields, func(f catalog.RefField) bool { return f.Relation != "" && f.Relation != "ownedBy" }) {
			t.Errorf("%s now has more relations than its owner: give %s a picture (made in kindDocs)", k.Name, doc.page)
		}
	}
	_, want[kindsPage] = replaceMade(t, kindsPage, "The page of each plugin explains its kinds, with a picture of how they connect where there is more than an owner.\n\n"+table)
	for plugin, doc := range kindDocs {
		if len(byPlugin[plugin]) == 0 {
			t.Errorf("kindDocs has %s, which has no kinds", plugin)
			continue
		}
		if doc.made {
			_, want[root+doc.page] = replaceMade(t, root+doc.page, kindsDiagram(t, kinds, byPlugin[plugin]))
		}
	}

	for page, text := range want {
		if *updateDocs {
			if err := os.WriteFile(page, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if old, err := os.ReadFile(page); err != nil || string(old) != text {
			t.Errorf("%s is not what the plugins declare: run go test -run TestPluginDocs -update in sdk/go/ (%v)", strings.TrimPrefix(page, root), err)
		}
	}
}

// architectures are the hand-drawn pictures of the main plugins.
var architectures = []string{root + "README.md", root + "../kigumi/docs/architecture.md", root + "../kigumi/README.md"}

var (
	mermaidBlock = regexp.MustCompile("(?s)```mermaid\n(flowchart.*?)\n```")
	drawnBox     = regexp.MustCompile(`\b([a-z]\w*)\(+\[?"([^"]*)"`)
	drawnArrow   = regexp.MustCompile(`(?:^|\s)([a-z]\w*)(?:\([^"]*"[^"]*"\]?\)+(?::::\w+)?)? -- "([^"]*)" --> ([a-z]\w*)`)
	contractName = regexp.MustCompile(`[a-z][a-z0-9-]*\.v[0-9]+\b`)
	breakTag     = regexp.MustCompile(`<br/>|, ?`)
)

// TestArchitectureDiagrams holds the hand-drawn pictures to the manifests:
// what an arrow with a contract points to provides it, what it comes from
// uses it, and each plugin named in such a box exists.
func TestArchitectureDiagrams(t *testing.T) {
	byName := map[string]pluginManifest{}
	for _, m := range readManifests(t) {
		byName[m.Name] = m
	}
	arrows := 0
	for _, page := range architectures {
		b, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		for _, block := range mermaidBlock.FindAllStringSubmatch(string(b), -1) {
			boxes := map[string]string{}
			for _, m := range drawnBox.FindAllStringSubmatch(block[1], -1) {
				boxes[m[1]] = m[2]
			}
			for _, line := range strings.Split(block[1], "\n") {
				a := drawnArrow.FindStringSubmatch(line)
				if a == nil {
					continue
				}
				for _, c := range contractName.FindAllString(strings.ReplaceAll(a[2], "-<br/>", "-"), -1) {
					arrows++
					to := pluginsIn(t, page, boxes[a[3]], byName)
					if !slices.ContainsFunc(to, func(m pluginManifest) bool { return slices.Contains(m.Provides, c) }) {
						t.Errorf("%s: nothing in the box %q provides %s", page, boxes[a[3]], c)
					}
					if a[1] == "core" {
						continue
					}
					from := pluginsIn(t, page, boxes[a[1]], byName)
					if !slices.ContainsFunc(from, func(m pluginManifest) bool { return m.uses(c) }) {
						t.Errorf("%s: nothing in the box %q uses %s", page, boxes[a[1]], c)
					}
				}
			}
		}
	}
	if arrows == 0 {
		t.Error("found no arrows with a contract")
	}
}

// pluginsIn are the plugins a box names under its title, such as
// <b>Sign-in</b><br/>auth-oidc. A title that ends in a hyphen starts each
// name: <b>docs-source-</b><br/>git, fs.
func pluginsIn(t *testing.T, page, box string, byName map[string]pluginManifest) []pluginManifest {
	t.Helper()
	title, rest, _ := strings.Cut(strings.TrimPrefix(box, "<b>"), "</b>")
	prefix := ""
	if strings.HasSuffix(title, "-") {
		prefix = title
	}
	var out []pluginManifest
	for _, n := range breakTag.Split(strings.TrimPrefix(rest, "<br/>"), -1) {
		if n = strings.TrimSpace(n); n == "" {
			continue
		}
		m, ok := byName[prefix+n]
		if !ok {
			t.Errorf("%s: a diagram names %s, which is no plugin", page, prefix+n)
			continue
		}
		out = append(out, m)
	}
	return out
}
