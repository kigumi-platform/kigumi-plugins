package main

import (
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A document is read from JSON as a file's YAML would be.
func TestJSONToNode(t *testing.T) {
	const doc = `{"s":"text","t":"true","n":"12","empty":"","lines":"a\nb","date":"2026-01-02","nul":null,"yes":true,"no":false,
		"int":12,"neg":-3,"big":9223372036854775807,"over":9223372036854775808,"whole":1.0,"f":0.25,"exp":1e30,"small":1e-7,"huge":1e999,
		"list":[1,"a",{"b":[]}],"map":{"x.y/z":{}},"~":"tilde"}`
	n, err := jsonToNode(json.RawMessage(doc))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := n.Decode(&got); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var want, have map[string]any
	dec := json.NewDecoder(strings.NewReader(strings.Replace(doc, "1e999", `"1e999"`, 1)))
	if err := dec.Decode(&want); err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(b, &have)
	w, _ := json.Marshal(want)
	h, _ := json.Marshal(have)
	if string(w) != string(h) {
		t.Errorf("read as\n%s\nwant\n%s", h, w)
	}
	// Written and read again, it is the same: each value has its own type.
	text, err := yaml.Marshal(n)
	if err != nil {
		t.Fatal(err)
	}
	var again map[string]any
	if err := yaml.Unmarshal(text, &again); err != nil {
		t.Fatal(err)
	}
	if a, _ := json.Marshal(again); string(a) != string(b) {
		t.Errorf("read again as\n%s\nwant\n%s", a, b)
	}
	if _, isString := got["t"].(string); !isString {
		t.Errorf(`"true" is read as %T`, got["t"])
	}
}
