package main

import (
	"fmt"
	"math"
	"net/url"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// The relations graph is laid out here, drawn as SVG by
// templates/relations.html and made interactive by web/graph.js: the entity
// in the middle, what points at it in columns to its left, what it points at
// to its right, each entity next to the one that led to it.

const (
	maxGraphNodes = 40
	nodeW, nodeH  = 216.0, 52.0
	// colGap leaves room between columns for the edges and their labels.
	colGap = 150.0
	rowGap = 20.0
	// graphMargin clears the arcs between entities in the outer columns.
	graphMargin = 72.0
	nameMax     = 20 // runes of the name shown in a node
	typeMax     = 14 // and of its type
)

// canonical maps the reverse type of each relation pair to its forward type,
// so that a pair (ownedBy/ownerOf) is drawn as one arrow.
var canonical = map[string]string{
	"ownerOf":         "ownedBy",
	"hasPart":         "partOf",
	"dependencyOf":    "dependsOn",
	"apiProvidedBy":   "providesApi",
	"apiConsumedBy":   "consumesApi",
	"hasMember":       "memberOf",
	"parentOf":        "childOf",
	"documentedBy":    "documents",
	"environmentOf":   "inEnvironment",
	"hasInstance":     "instanceOf",
	"linkedFrom":      "linksTo",
	"repositoryOf":    "usesRepository",
	"secretStoreOf":   "usesSecretStore",
	"usesSharedStore": "sharedWith",
	"runsFor":         "runsAs",
	"triggers":        "triggeredBy",
}

type graphNode struct {
	Ref, Kind, KindRef, Name, Label, Type, Href string
	Icon                                        string // the href of its kind's symbol (kindStyles)
	// Title, Description, Lifecycle and Owner are for the node's details.
	Title, Description, Lifecycle string
	Owner, OwnerHref              string
	X, Y                          float64
	Center, Missing               bool

	depth    int
	parent   *graphNode
	kids     []*graphNode
	side     float64 // -1 left of the centre, 1 right of it
	relation string  // the label of the edge from parent
}

// graphEdge is an arrow. Extra edges join entities that are each reached
// another way, and stay in the background. Labelled edges show their label;
// the others show it when they are in focus.
type graphEdge struct {
	Type, Path string
	LX, LY, LW float64
	Extra      bool
	Labelled   bool

	from, to *graphNode
}

// Left is where the label's pill starts; for templates.
func (e graphEdge) Left() float64 { return -e.LW / 2 }

// From and To are the ends' refs; for templates.
func (e graphEdge) From() string { return e.from.Ref }
func (e graphEdge) To() string   { return e.to.Ref }

// graphLabel names the edges from one entity that share a relation, in place
// of a label on each.
type graphLabel struct {
	Text    string
	X, Y, W float64
}

// Left is where the pill starts; for templates.
func (l graphLabel) Left() float64 { return -l.W / 2 }

type graphView struct {
	Nodes  []*graphNode
	Edges  []graphEdge
	Labels []graphLabel
	// ViewBox is the drawing's bounds, Width and Height its natural size.
	ViewBox       string
	Width, Height float64
	// Kinds within reach, as kind refs, for the legend, shown or not; Hidden
	// counts entities left out at the cap.
	Kinds  []string
	Hidden int

	depth  int
	hide   []string // kind refs filtered out, sorted
	labels map[string]string
}

// KindLabel is how a kind ref of Kinds reads; for templates.
func (g *graphView) KindLabel(kref string) string { return g.labels[kref] }

// Alone reports that the entity has no relations, filters aside.
func (g *graphView) Alone() bool { return len(g.Nodes) == 1 && len(g.hide) == 0 }

// Off reports that kind is filtered out; for templates.
func (g *graphView) Off(kind string) bool { return slices.Contains(g.hide, kind) }

// Toggle is the query that flips kind's filter; for templates.
func (g *graphView) Toggle(kind string) string {
	hide := slices.Clone(g.hide)
	if i := slices.Index(hide, kind); i >= 0 {
		hide = slices.Delete(hide, i, i+1)
	} else {
		hide = append(hide, kind)
		slices.Sort(hide)
	}
	return graphQuery(g.depth, hide)
}

// AtDepth is the query for depth hops under the same filters; for templates.
func (g *graphView) AtDepth(depth int) string { return graphQuery(depth, g.hide) }

func graphQuery(depth int, hide []string) string {
	var q []string
	if depth > 1 {
		q = append(q, fmt.Sprintf("depth=%d", depth))
	}
	if len(hide) > 0 {
		kinds := make([]string, len(hide))
		for i, k := range hide {
			kinds[i] = url.QueryEscape(k)
		}
		q = append(q, "hide="+strings.Join(kinds, ","))
	}
	if len(q) == 0 {
		return ""
	}
	return "?" + strings.Join(q, "&")
}

// neighbourhood returns e and the entities up to hops relations away in x,
// without regard to permissions, at most limit of them. readable is asked
// about these and their relation targets in one batch.
func neighbourhood(x *index, e *Entity, hops, limit int) []*Entity {
	out := []*Entity{e}
	seen := map[string]bool{e.Ref(): true}
	frontier := []*Entity{e}
	for d := 0; d < hops && len(frontier) > 0; d++ {
		var next []*Entity
		for _, n := range frontier {
			for _, rel := range n.Relations {
				t := x.get(rel.TargetRef)
				if t == nil || seen[t.Ref()] {
					continue
				}
				if len(out) >= limit {
					return out
				}
				seen[t.Ref()] = true
				out = append(out, t)
				next = append(next, t)
			}
		}
		frontier = next
	}
	return out
}

// graphWalk is what a walk from the centre reached.
type graphWalk struct {
	root   *graphNode
	nodes  map[string]*graphNode
	order  []*graphNode
	hidden int
}

// walkGraph goes from center through entities the user may read, depth
// relations deep. It stops at the kinds in hide, so that what it reaches
// stays joined to the centre; the centre itself is always there.
func walkGraph(x *index, rs *readSet, center *Entity, depth int, prefix string, hide []string) graphWalk {
	root := newGraphNode(x, rs, center, prefix)
	root.Center = true
	nodes := map[string]*graphNode{root.Ref: root}
	order := []*graphNode{root}
	hidden := 0
	frontier := []*graphNode{root}
	for d := 1; d <= depth && len(frontier) > 0; d++ {
		var next []*graphNode
		for _, n := range frontier {
			if n.Missing {
				continue
			}
			for _, rel := range x.get(n.Ref).Relations {
				if nodes[rel.TargetRef] != nil {
					continue
				}
				t := x.get(rel.TargetRef)
				if t != nil && !rs.can(t) {
					continue
				}
				var c *graphNode
				if t == nil {
					c = missingNode(x, rel.TargetRef)
				} else {
					c = newGraphNode(x, rs, t, prefix)
				}
				if slices.Contains(hide, c.KindRef) {
					continue
				}
				if len(order) >= maxGraphNodes {
					hidden++
					continue
				}
				c.depth, c.parent = d, n
				n.kids = append(n.kids, c)
				nodes[c.Ref] = c
				order = append(order, c)
				next = append(next, c)
			}
		}
		frontier = next
	}
	return graphWalk{root, nodes, order, hidden}
}

// buildGraph walks from center, leaving out the kinds in hide, and lays the
// result out.
func buildGraph(x *index, rs *readSet, center *Entity, depth int, prefix string, hide []string) *graphView {
	g := &graphView{depth: depth}
	w := walkGraph(x, rs, center, depth, prefix, hide)
	root, nodes, order := w.root, w.nodes, w.order
	g.Hidden = w.hidden

	// An edge to each node from the one it was reached from, which decide the
	// layout, then the other relations between the nodes.
	joined := map[[2]string]bool{}
	for _, n := range order[1:] {
		e := treeEdge(x, n.parent, n)
		n.relation = e.Type
		switch {
		case n.parent != root:
			n.side = n.parent.side
		case e.from == root:
			n.side = 1
		default:
			n.side = -1
		}
		joined[pair(n.Ref, n.parent.Ref)] = true
		g.Edges = append(g.Edges, e)
	}
	for _, n := range order {
		if n.Missing {
			continue
		}
		for _, rel := range x.get(n.Ref).Relations {
			t := nodes[rel.TargetRef]
			if t == nil || t == n || joined[pair(n.Ref, t.Ref)] {
				continue
			}
			joined[pair(n.Ref, t.Ref)] = true
			e := treeEdge(x, n, t)
			e.Extra = true
			g.Edges = append(g.Edges, e)
		}
	}

	layout(root)
	for i := range g.Edges {
		g.Edges[i].place()
	}
	g.label()

	// The legend keeps a filtered kind, to turn it back on, and one that a
	// filter cut off.
	reached := order
	if len(hide) > 0 {
		reached = append(slices.Clone(order), walkGraph(x, rs, center, depth, prefix, nil).order...)
	}
	kinds := map[string]bool{}
	g.labels = map[string]string{}
	for _, n := range reached {
		if !n.Missing {
			kinds[n.KindRef] = true
			g.labels[n.KindRef] = x.kindLabel(n.KindRef)
		}
	}
	for k := range kinds {
		g.Kinds = append(g.Kinds, k)
	}
	sort.Strings(g.Kinds)
	for _, k := range hide {
		if kinds[k] && !slices.Contains(g.hide, k) {
			g.hide = append(g.hide, k)
		}
	}
	slices.Sort(g.hide)
	g.Nodes = order
	g.frame()
	return g
}

// pair is the two refs in a fixed order, to name the link between them.
func pair(a, b string) [2]string {
	if a > b {
		a, b = b, a
	}
	return [2]string{a, b}
}

func newGraphNode(x *index, rs *readSet, e *Entity, prefix string) *graphNode {
	title := e.Metadata.Title
	if title == "" {
		title = e.Metadata.Name
	}
	typ := specString(e, "type")
	n := &graphNode{Ref: e.Ref(), Kind: e.Kind, KindRef: e.KindRef(), Name: e.Metadata.Name, Label: shorten(title, nameMax), Type: shorten(typ, typeMax),
		Href: entityHref(prefix, e), Title: title, Description: e.Metadata.Description, Lifecycle: specString(e, "lifecycle")}
	// An owner the user may not read is left out, as in redact.
	for _, rel := range e.Relations {
		if rel.Type != "ownedBy" {
			continue
		}
		o := x.get(rel.TargetRef)
		if o == nil {
			n.Owner = rel.TargetRef
		} else if rs.can(o) {
			n.Owner, n.OwnerHref = o.Ref(), entityHref(prefix, o)
		}
		break
	}
	return n
}

func missingNode(x *index, ref string) *graphNode {
	kind, kref, name := "", "", ref
	if k, _, ok := strings.Cut(ref, ":"); ok {
		kind, kref = x.kindName(k), k
	}
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		name = ref[i+1:]
	}
	return &graphNode{Ref: ref, Kind: kind, KindRef: kref, Name: name, Label: shorten(name, nameMax), Title: name, Missing: true}
}

func shorten(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit-1]) + "…"
}

// treeEdge is the edge between parent and child, labelled with the
// relations between them and pointing the forward way of the first.
func treeEdge(x *index, parent, child *graphNode) graphEdge {
	e := graphEdge{from: parent, to: child}
	var types []string
	for _, rel := range x.get(parent.Ref).Relations {
		if rel.TargetRef != child.Ref {
			continue
		}
		typ, flip := rel.Type, false
		if fwd, ok := canonical[typ]; ok {
			typ, flip = fwd, true
		}
		if len(types) == 0 && flip {
			e.from, e.to = child, parent
		}
		if !slices.Contains(types, typ) {
			types = append(types, typ)
		}
	}
	e.Type = strings.Join(types, ", ")
	return e
}

// place sets the edge's curve, once the nodes are laid out: from the side of
// one node to the facing side of the other, or for two in one column an arc
// on the side away from the centre. It ends a little short for the arrowhead.
func (e *graphEdge) place() {
	a, b := e.from, e.to
	if a.X == b.X {
		s := a.side
		if s == 0 {
			s = 1
		}
		x := a.X + s*nodeW/2
		d := s * math.Min(graphMargin-12, 28+math.Abs(b.Y-a.Y)/6)
		e.Path = fmt.Sprintf("M%g %g C%g %g %g %g %g %g", round1(x), a.Y, round1(x+d), a.Y, round1(x+d), b.Y, round1(x+2*s), b.Y)
		e.LX, e.LY = round1(x+d*.75), round1((a.Y+b.Y)/2)
	} else {
		s := 1.0
		if b.X < a.X {
			s = -1
		}
		x1, x2 := a.X+s*nodeW/2, b.X-s*(nodeW/2+2)
		c := (x2 - x1) / 2
		e.Path = fmt.Sprintf("M%g %g C%g %g %g %g %g %g", round1(x1), a.Y, round1(x1+c), a.Y, round1(x2-c), b.Y, round1(x2), b.Y)
		e.LX, e.LY = round1((x1+x2)/2), round1((a.Y+b.Y)/2)
	}
	e.LW = labelWidth(e.Type)
}

// labelWidth is the width of the pill around text, near enough.
func labelWidth(text string) float64 {
	return float64(utf8.RuneCountInString(text))*6 + 14
}

// label picks what shows a label: one for the edges from an entity that share
// a relation, else the edge itself. Extra edges have none until in focus.
func (g *graphView) label() {
	type key struct {
		parent *graphNode
		side   float64
		typ    string
	}
	groups := map[key][]int{}
	var keys []key
	for i := range g.Edges {
		e := &g.Edges[i]
		if e.Extra {
			continue
		}
		child := e.to
		if child.parent != e.from {
			child = e.from
		}
		k := key{child.parent, child.side, e.Type}
		if groups[k] == nil {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], i)
	}
	for _, k := range keys {
		idx := groups[k]
		if len(idx) == 1 {
			g.Edges[idx[0]].Labelled = true
			continue
		}
		var x, y float64
		for _, i := range idx {
			e := g.Edges[i]
			x, y = x+e.LX, y+e.LY
		}
		n := float64(len(idx))
		text := fmt.Sprintf("%s ×%d", k.typ, len(idx))
		g.Labels = append(g.Labels, graphLabel{Text: text, X: round1(x / n), Y: round1(y / n), W: labelWidth(text)})
	}
}

// layout places the nodes in columns, a column for each step from root, each
// side of it on its own. A node with no children takes the next row of its
// side and one with children sits level with the middle of them, so what it
// leads to stays beside it and no two nodes in a column meet. The children of
// a node are in order of relation, so that those sharing one are together.
func layout(root *graphNode) {
	for _, side := range []float64{-1, 1} {
		var first []*graphNode
		for _, k := range root.kids {
			if k.side == side {
				first = append(first, k)
			}
		}
		if len(first) == 0 {
			continue
		}
		row := 0.0
		var place func(kids []*graphNode)
		place = func(kids []*graphNode) {
			sort.SliceStable(kids, func(i, j int) bool {
				if kids[i].relation != kids[j].relation {
					return kids[i].relation < kids[j].relation
				}
				return kids[i].Ref < kids[j].Ref
			})
			for _, n := range kids {
				n.X = side * float64(n.depth) * (nodeW + colGap)
				if len(n.kids) == 0 {
					n.Y = row
					row += nodeH + rowGap
					continue
				}
				place(n.kids)
				n.Y = (n.kids[0].Y + n.kids[len(n.kids)-1].Y) / 2
			}
		}
		place(first)
		// Level with root, which sits at 0.
		mid := (first[0].Y + first[len(first)-1].Y) / 2
		var shift func(kids []*graphNode)
		shift = func(kids []*graphNode) {
			for _, n := range kids {
				n.Y = round1(n.Y - mid)
				shift(n.kids)
			}
		}
		shift(first)
	}
}

func round1(f float64) float64 { return math.Round(f*10) / 10 }

// frame sets the view box to the nodes' bounds.
func (g *graphView) frame() {
	minX, minY, maxX, maxY := 0.0, 0.0, 0.0, 0.0
	for _, n := range g.Nodes {
		minX, maxX = math.Min(minX, n.X), math.Max(maxX, n.X)
		minY, maxY = math.Min(minY, n.Y), math.Max(maxY, n.Y)
	}
	x0, y0 := minX-nodeW/2-graphMargin, minY-nodeH/2-graphMargin
	g.Width, g.Height = round1(maxX-minX+nodeW+2*graphMargin), round1(maxY-minY+nodeH+2*graphMargin)
	g.ViewBox = fmt.Sprintf("%g %g %g %g", round1(x0), round1(y0), g.Width, g.Height)
}
