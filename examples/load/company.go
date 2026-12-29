package main

import (
	"bufio"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
)

// company is a made-up organization of about size entities. The same size
// gives the same company, so runs can be compared.
//
// Of 1,000 entities about 100 are people and 20 groups: departments, their
// divisions and teams. Each team owns systems, with services, their instances
// in each environment, APIs with a definition, and databases.
type company struct {
	size, people   int
	divisions      []string
	teams          []team
	components     []string // refs, as in a URL: component/default/name
	apis, docs     []string
	counts         map[string]int
	files          int
	bytes, entries int64
	r              *rand.Rand
}

type team struct {
	name, division string
	members        []string
	owns           []string // components, as in a URL
}

const (
	perTeam      = 60 // entities a team owns, about
	apiPaths     = 12 // of each API's definition: about 5 KB
	person       = "person-%05d"
	admin        = "admin-%d"
	admins       = 10
	namespace    = "default"
	environments = "kigumi-system"
)

var (
	words = []string{"payments", "ledger", "checkout", "billing", "search", "gateway", "orders", "catalog", "identity", "notify",
		"shipping", "pricing", "returns", "loyalty", "fraud", "invoices", "reports", "inventory", "media", "support"}
	parts     = []string{"api", "worker", "web", "sync", "importer", "scheduler", "proxy", "store"}
	languages = []string{"go", "java", "python", "typescript", "rust"}
	envs      = []struct{ name, tier string }{{"prod", "production"}, {"staging", "staging"}, {"dev", "development"}}
	given     = []string{"Aiko", "Ben", "Chiara", "Dewi", "Emre", "Farah", "Goran", "Hana", "Ivan", "Juno", "Kofi", "Lena", "Mateo", "Nadia", "Omar", "Priya"}
	family    = []string{"Example", "Sample", "Placeholder", "Specimen", "Template", "Standin", "Mockup", "Fixture"}
)

// makeCompany writes a company to dir: its catalog in dir/catalog, a file for
// each team, and its docs in dir/docs.
func makeCompany(dir string, size int) (*company, error) {
	c := &company{size: size, people: max(size/10, 20), counts: map[string]int{}, r: rand.New(rand.NewPCG(uint64(size), 7))}
	for i := range max(size/1000, 2) {
		c.divisions = append(c.divisions, fmt.Sprintf("division-%02d", i))
	}
	for i := range max(size*85/100/perTeam, 4) {
		c.teams = append(c.teams, team{name: fmt.Sprintf("team-%s-%03d", words[i%len(words)], i), division: c.divisions[i%len(c.divisions)]})
	}
	for i := range c.people {
		t := &c.teams[i%len(c.teams)]
		t.members = append(t.members, fmt.Sprintf(person, i))
	}
	for _, d := range []string{"catalog", "docs/handbook"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			return nil, err
		}
	}
	if err := c.file(dir, "catalog/organization.yaml", c.organization); err != nil {
		return nil, err
	}
	for i := range c.teams {
		if err := c.file(dir, "catalog/"+c.teams[i].name+".yaml", func(w *bufio.Writer) { c.team(w, i) }); err != nil {
			return nil, err
		}
	}
	return c, c.handbook(filepath.Join(dir, "docs", "handbook"))
}

func (c *company) file(dir, name string, write func(*bufio.Writer)) error {
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	write(w)
	err = w.Flush()
	if st, e := f.Stat(); e == nil {
		c.bytes += st.Size()
	}
	c.files++
	if e := f.Close(); err == nil {
		err = e
	}
	return err
}

// entity writes one, with spec's lines indented by two.
func (c *company) entity(w *bufio.Writer, kind, ns, name, title, about, more, spec string) {
	c.counts[kind]++
	c.entries++
	fmt.Fprintf(w, "---\napiVersion: kigumi/v1\nkind: %s\nmetadata:\n  name: %s\n  namespace: %s\n  title: %s\n", kind, name, ns, title)
	if about != "" {
		fmt.Fprintf(w, "  description: %s\n", about)
	}
	fmt.Fprint(w, more, "spec:\n", spec)
}

func (c *company) organization(w *bufio.Writer) {
	c.entity(w, "Group", namespace, "admins", "Administrators", "Run the platform", "", "  type: team\n")
	for i := range admins {
		name := fmt.Sprintf(admin, i)
		c.entity(w, "User", namespace, name, title(name), "", "", "  profile: {displayName: "+title(name)+", email: "+name+"@corp.example}\n  memberOf: [admins]\n")
	}
	c.entity(w, "Group", namespace, "company", "Company", "Everyone", "", "  type: organization\n")
	for _, d := range c.divisions {
		c.entity(w, "Group", namespace, d, title(d), "Teams that work on the same part of the business", "", "  type: division\n  parent: company\n")
		c.entity(w, "Domain", namespace, d, title(d), "What "+d+" builds and runs", "", "  owner: "+d+"\n")
	}
	for _, e := range envs {
		c.entity(w, "Environment", environments, e.name, title(e.name), "", "  access:\n    - {role: everyone, permissions: [catalog.entity.read]}\n",
			"  owner: group:default/admins\n  tier: "+e.tier+"\n")
	}
	c.entity(w, "Documentation", environments, "handbook", "Handbook", "How we build and run services", "", "  type: guide\n  owner: admins\n  source: fs:handbook\n")
	c.docs = append(c.docs, environments+"/handbook")
	c.entries++
	fmt.Fprint(w, scorecard)
}

// scorecard measures all that teams own, with facts of several plugins.
const scorecard = `---
apiVersion: scorecard.kigumi/v1
kind: Scorecard
metadata:
  name: production-ready
  namespace: ` + environments + `
  title: Production ready
  access:
    - {role: everyone, permissions: [catalog.entity.read]}
spec:
  owner: group:default/admins
  match: {kinds: [component, instance, api, resource, system]}
  badge: true
  checks:
    - {id: owned, title: Has an owner, level: bronze, message: Set spec.owner., when: entity.kind != "Instance", expression: has(entity.spec.owner)}
    - {id: clean, title: No catalog errors, level: silver, message: Fix the errors on its page., expression: facts.catalog.errors == 0}
    - {id: tidy, title: No catalog warnings, level: gold, message: Fix the warnings on its page., expression: facts.catalog.warnings == 0}
    - {id: live, title: In production, level: gold, message: Set spec.lifecycle., when: entity.kind == "Component", expression: entity.spec.lifecycle == "production"}
    - {id: deployed, title: Deployed lately, level: gold, message: Deploy it., when: 'entity.kind in ["Component", "Instance"]', expression: 'now - facts.deployments.lastProductionAt < duration("2160h")'}
    - {id: documented, title: Has docs, level: gold, message: Write a runbook., when: entity.kind == "Component", expression: facts.docs.count > 0}
`

// measured is how many entities scorecard is for.
func (c *company) measured() (n int) {
	for _, kind := range []string{"Component", "Instance", "API", "Resource", "System"} {
		n += c.counts[kind]
	}
	return n
}

// team writes a team, its people, and what it owns until its share is full.
func (c *company) team(w *bufio.Writer, i int) {
	t := &c.teams[i]
	c.entity(w, "Group", namespace, t.name, title(t.name), "Builds and runs "+words[i%len(words)], "", "  type: team\n  parent: "+t.division+"\n")
	for _, p := range t.members {
		name := given[c.r.IntN(len(given))] + " " + family[c.r.IntN(len(family))]
		c.entity(w, "User", namespace, p, name, "", "", fmt.Sprintf("  profile: {displayName: %s, email: %s@corp.example}\n  memberOf: [%s]\n", name, p, t.name))
	}
	share := c.size * 85 / 100 / len(c.teams)
	for n, wrote := 0, 0; wrote < share; n++ {
		wrote += c.system(w, t, i, n)
	}
}

// system writes a system with an API, a database and services, each with an
// instance in every environment, and answers how many entities that made.
func (c *company) system(w *bufio.Writer, t *team, i, n int) int {
	was := c.entries
	word := words[(i+n)%len(words)]
	sys := fmt.Sprintf("%s-%03d-%d", word, i, n)
	owned := "  owner: " + t.name + "\n  system: " + sys + "\n"
	c.entity(w, "System", namespace, sys, title(sys), "Everything that has to do with "+word, "", "  owner: "+t.name+"\n  domain: "+t.division+"\n")
	api, db := sys+"-api", sys+"-db"
	c.entity(w, "API", namespace, api, title(api), "Read and change "+word, "", "  type: openapi\n  lifecycle: production\n"+owned+"  definition: |\n"+definition(sys, word))
	c.apis = append(c.apis, "api/default/"+api)
	c.entity(w, "Resource", namespace, db, title(db), "The PostgreSQL database of "+sys, "", "  type: database\n"+owned)
	for s, part := range parts[:2+c.r.IntN(3)] {
		name := sys + "-" + part
		lang := languages[c.r.IntN(len(languages))]
		life := []string{"production", "production", "production", "experimental", "deprecated"}[c.r.IntN(5)]
		more := fmt.Sprintf("  labels: {language: %s, tier: \"%d\"}\n  annotations:\n    example.com/dashboard: https://grafana.example.com/d/%s\n    example.com/on-call: https://pager.example.com/%s\n  tags: [%s, %s]\n  links:\n    - {url: \"https://runbooks.example.com/%s\", title: Runbook}\n",
			lang, 1+c.r.IntN(3), name, t.name, lang, word, name)
		spec := "  type: service\n  lifecycle: " + life + "\n" + owned + "  dependsOn: [resource:" + db
		if len(c.components) > 0 { // on another team's, as in real life
			other := c.components[c.r.IntN(len(c.components))]
			spec += ", component:" + other[strings.LastIndexByte(other, '/')+1:]
		}
		spec += "]\n"
		if s == 0 {
			spec += "  providesApis: [" + api + "]\n"
		} else if len(c.apis) > 1 {
			other := c.apis[c.r.IntN(len(c.apis))]
			spec += "  consumesApis: [" + other[strings.LastIndexByte(other, '/')+1:] + "]\n"
		}
		c.entity(w, "Component", namespace, name, title(name), "Handles "+word+" for the "+words[(i+n+s+1)%len(words)]+" team, day and night", more, spec)
		c.components = append(c.components, "component/default/"+name)
		t.owns = append(t.owns, "component/default/"+name)
		for _, e := range envs {
			c.entity(w, "Instance", namespace, name+"-"+e.name, title(name)+" in "+e.name, "", "", "  instanceOf: "+name+"\n  environment: "+environments+"/"+e.name+"\n")
		}
	}
	return int(c.entries - was)
}

// definition is an API's OpenAPI document, indented for a YAML block.
func definition(name, word string) string {
	var b strings.Builder
	line := func(depth int, format string, args ...any) {
		fmt.Fprintf(&b, "    %s"+format+"\n", append([]any{strings.Repeat("  ", depth)}, args...)...)
	}
	line(0, "openapi: 3.1.0")
	line(0, "info: {title: %s, version: 1.4.0, description: Read and change %s.}", title(name), word)
	line(0, "paths:")
	for i := range apiPaths {
		line(1, "/%s/%s:", word, parts[i%len(parts)]+fmt.Sprint(i))
		line(2, "get:")
		line(3, "operationId: get%d", i)
		line(3, "summary: Lists what %s holds, newest first", word)
		line(3, "parameters:")
		line(4, "- {name: limit, in: query, description: How many to answer, schema: {type: integer, maximum: 100}}")
		line(3, "responses:")
		line(4, "\"200\": {description: A page of them}")
		line(4, "\"404\": {description: There is none}")
	}
	return b.String()
}

// handbook writes docs for search and pages: a page for every 100 entities,
// at most 500.
func (c *company) handbook(dir string) error {
	pages := min(max(c.size/100, 20), 500)
	for i := range pages {
		word := words[i%len(words)]
		name := fmt.Sprintf("page-%03d.md", i)
		if i == 0 {
			name = "README.md"
		}
		err := c.file(dir, name, func(w *bufio.Writer) {
			fmt.Fprintf(w, "# %s, part %d\n\nHow teams work with %s.\n", title(word), i, word)
			for s := range 12 {
				fmt.Fprintf(w, "\n## %s step %d\n\n", title(parts[s%len(parts)]), s)
				for range 6 {
					fmt.Fprintf(w, "When %s changes, the %s %s tells the %s team, and they check the %s first. ", word,
						words[c.r.IntN(len(words))], parts[c.r.IntN(len(parts))], words[c.r.IntN(len(words))], parts[c.r.IntN(len(parts))])
				}
				fmt.Fprintf(w, "\n\n```sh\n%sctl %s --all\n```\n\nSee [the next page](page-%03d.md).\n", word, parts[s%len(parts)], max(1, (i+1)%pages))
			}
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func title(name string) string {
	name = strings.ReplaceAll(name, "-", " ")
	return strings.ToUpper(name[:1]) + name[1:]
}
