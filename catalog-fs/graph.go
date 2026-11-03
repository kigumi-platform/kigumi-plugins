package main

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
)

// The relations graph is laid out here and drawn as SVG by
// templates/relations.html: the entity in the middle, entities one relation
// away on a ring around it, two away on an outer ring next to the entity that
// led to them.

const (
	maxGraphNodes = 40
	nodeW, nodeH  = 168.0, 48.0
	// nodeGap is the least distance between the centres of two nodes on a
	// ring: over the node's diagonal, so they never overlap whichever way they
	// sit from each other, with room for the edges between.
	nodeGap     = 200.0
	ringStep    = 240.0
	graphMargin = 24.0
	// stretchX widens the rings into ellipses: nodes are wider than tall, and
	// edges to the sides need room for their labels.
	stretchX = 1.5
	nameMax  = 22 // runes of the name shown in a node
)

// canonical maps the reverse type of each relation pair to its forward type,
// so that a pair (ownedBy/ownerOf) is drawn as one arrow.
var canonical = map[string]string{
	"ownerOf":       "ownedBy",
	"hasPart":       "partOf",
	"dependencyOf":  "dependsOn",
	"apiProvidedBy": "providesApi",
	"apiConsumedBy": "consumesApi",
	"hasMember":     "memberOf",
	"parentOf":      "childOf",
}

type graphNode struct {
	Ref, Kind, Name, Label, Type, Href string
	X, Y                               float64
	Center, Missing                    bool

	depth  int
	parent *graphNode
	kids   []*graphNode
	weight float64
	a0, a1 float64 // the angle sector given to this node and its children
	angle  float64
}

type graphEdge struct {
	Type                   string
	X1, Y1, X2, Y2, LX, LY float64

	from, to *graphNode
}

type graphView struct {
	Nodes   []*graphNode
	Edges   []graphEdge
	ViewBox string
	// MinWidth keeps big graphs legible: the box scrolls instead of shrinking
	// the drawing below it.
	MinWidth float64
	// Kinds present, for the legend; Hidden counts entities left out at the cap.
	Kinds  []string
	Hidden int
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

// buildGraph walks from center through entities the user may read, depth
// relations deep, and lays the result out.
func buildGraph(x *index, rs *readSet, center *Entity, depth int, prefix string) *graphView {
	g := &graphView{}
	root := newGraphNode(center, prefix)
	root.Center = true
	nodes := map[string]*graphNode{root.Ref: root}
	order := []*graphNode{root}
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
				if len(order) >= maxGraphNodes {
					g.Hidden++
					continue
				}
				var c *graphNode
				if t == nil {
					c = missingNode(rel.TargetRef)
				} else {
					c = newGraphNode(t, prefix)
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

	// One edge per node, to the node it was reached from: edges between
	// neighbours (all owned by the same group, say) would cross the drawing.
	for _, n := range order[1:] {
		g.Edges = append(g.Edges, treeEdge(x, n.parent, n))
	}

	layout(root, order)
	for i := range g.Edges {
		g.Edges[i].place()
	}

	kinds := map[string]bool{}
	for _, n := range order {
		if !n.Missing {
			kinds[n.Kind] = true
		}
	}
	for k := range kinds {
		g.Kinds = append(g.Kinds, k)
	}
	sort.Strings(g.Kinds)
	g.Nodes = order
	g.frame()
	return g
}

func newGraphNode(e *Entity, prefix string) *graphNode {
	label := e.Metadata.Title
	if label == "" {
		label = e.Metadata.Name
	}
	typ, _ := e.Spec["type"].(string)
	return &graphNode{Ref: e.Ref(), Kind: e.Kind, Name: e.Metadata.Name, Label: shorten(label), Type: shorten(typ), Href: entityHref(prefix, e)}
}

func missingNode(ref string) *graphNode {
	kind, name := "", ref
	if k, _, ok := strings.Cut(ref, ":"); ok {
		kind = kinds[k]
	}
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		name = ref[i+1:]
	}
	return &graphNode{Ref: ref, Kind: kind, Name: name, Label: shorten(name), Missing: true}
}

func shorten(s string) string {
	r := []rune(s)
	if len(r) <= nameMax {
		return s
	}
	return string(r[:nameMax-1]) + "…"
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

// place sets the line from the border of one node to the other's, once the
// nodes are laid out, ending a little short so the arrowhead shows.
func (e *graphEdge) place() {
	a, b := e.from, e.to
	dx, dy := b.X-a.X, b.Y-a.Y
	ta, tb := borderT(dx, dy, 2), borderT(dx, dy, 6)
	e.X1, e.Y1 = round1(a.X+dx*ta), round1(a.Y+dy*ta)
	e.X2, e.Y2 = round1(b.X-dx*tb), round1(b.Y-dy*tb)
	e.LX, e.LY = round1(a.X+dx/2), round1(a.Y+dy/2)
}

// borderT is the fraction of (dx, dy) from a node's centre to its border, plus pad.
func borderT(dx, dy, pad float64) float64 {
	t := math.Inf(1)
	if dx != 0 {
		t = math.Min(t, (nodeW/2+pad)/math.Abs(dx))
	}
	if dy != 0 {
		t = math.Min(t, (nodeH/2+pad)/math.Abs(dy))
	}
	if math.IsInf(t, 1) || t > 0.5 {
		return 0.5
	}
	return t
}

// layout places the nodes on rings around root. Each node gets a sector of
// the circle in proportion to how many descendants it has, and its children
// share that sector, so subtrees stay together. Each ring is then made large
// enough that its two closest nodes are nodeGap apart.
func layout(root *graphNode, order []*graphNode) {
	var weigh func(n *graphNode) float64
	weigh = func(n *graphNode) float64 {
		n.weight = 0
		for _, k := range n.kids {
			n.weight += weigh(k)
		}
		n.weight = math.Max(n.weight, 1)
		return n.weight
	}
	weigh(root)

	root.a0, root.a1 = -math.Pi/2, 3*math.Pi/2
	var sector func(n *graphNode)
	sector = func(n *graphNode) {
		a := n.a0
		for _, k := range n.kids {
			span := (n.a1 - n.a0) * k.weight / n.weight
			k.a0, k.a1, k.angle = a, a+span, a+span/2
			a += span
			sector(k)
		}
	}
	sector(root)
	if len(root.kids) == 1 {
		root.kids[0].angle = 0 // a single neighbour sits to the right
	}

	rings := map[int][]float64{}
	for _, n := range order[1:] {
		rings[n.depth] = append(rings[n.depth], n.angle)
	}
	radius := map[int]float64{0: 0}
	for d := 1; len(rings[d]) > 0; d++ {
		radius[d] = radius[d-1] + ringStep
		as := rings[d]
		if len(as) < 2 {
			continue
		}
		sort.Float64s(as)
		gap := as[0] + 2*math.Pi - as[len(as)-1]
		for i := 1; i < len(as); i++ {
			gap = math.Min(gap, as[i]-as[i-1])
		}
		// The chord between the closest two is 2r·sin(gap/2).
		if gap < math.Pi {
			radius[d] = math.Max(radius[d], nodeGap/(2*math.Sin(gap/2)))
		}
	}
	for _, n := range order[1:] {
		n.X, n.Y = round1(stretchX*radius[n.depth]*math.Cos(n.angle)), round1(radius[n.depth]*math.Sin(n.angle))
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
	w, h := maxX-minX+nodeW+2*graphMargin, maxY-minY+nodeH+2*graphMargin
	g.ViewBox = fmt.Sprintf("%g %g %g %g", round1(x0), round1(y0), round1(w), round1(h))
	g.MinWidth = round1(math.Min(w, math.Max(640, w*0.55)))
}
