package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// An index built with what was read before is the one built anew, whatever
// changed, and leaves the one before as it was.
func TestReadOnceSameIndex(t *testing.T) {
	s, ticks := newTestServer(t)
	c := coreOf(s)
	c.setDefaulter("defs", &testDefaulter{kinds: []string{"defaultrule.defaults.kigumi"}, fill: envFill})
	root := t.TempDir()
	extra := defaultsConfig(t)
	seen := func(x *index) string {
		b, err := json.Marshal([]any{x.entities, x.problems})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	more := `---
apiVersion: kigumi/v1
kind: Component
metadata: {name: extra}
spec: {type: service, lifecycle: production, owner: nobody, surprise: 1}
`
	for i, doc := range []string{
		defaultsFixture,
		defaultsFixture + more,
		defaultsFixture + strings.Replace(more, "nobody", "somebody", 1),
		more + defaultsFixture, // moved: other lines
		defaultsFixture,
	} {
		writeFile(t, root, "all.yaml", doc)
		var before *index
		var was string
		if i == 0 {
			configure(t, s, root, extra)
		} else {
			before = s.index()
			was = seen(before)
			ticks.tick()
			if before == s.index() {
				t.Fatalf("step %d: no new index", i)
			}
			if seen(before) != was {
				t.Errorf("step %d changed the index before", i)
			}
		}
		fresh, _ := newTestServer(t)
		coreOf(fresh).setDefaulter("defs", &testDefaulter{kinds: []string{"defaultrule.defaults.kigumi"}, fill: envFill})
		configure(t, fresh, root, extra)
		if got, want := seen(s.index()), seen(fresh.index()); got != want {
			t.Errorf("step %d:\n%s\nwant\n%s", i, got, want)
		}
	}
}

// What is read of a document has every field decoding sets.
func TestAsReadWhole(t *testing.T) {
	n, err := jsonToNode(json.RawMessage(`{"apiVersion":"kigumi/v1","kind":"Component","metadata":{"name":"a","title":"A","description":"d","labels":{"a":"b"},"annotations":{"c":"d"},"tags":["t"],"links":[{"url":"https://example.com"}]},"spec":{"type":"service","lifecycle":"production","owner":"x"}}`))
	if err != nil {
		t.Fatal(err)
	}
	e, _ := decodeEntity(n, nil)
	if e == nil || len(e.links) == 0 {
		t.Fatalf("%+v", e)
	}
	if got := newAsRead(e).entity(); !reflect.DeepEqual(got, e) {
		t.Errorf("%+v\nwant\n%+v", got, e)
	}
}
