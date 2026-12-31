package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// jsBuiltins are the property names the pages use that are the browser's
// or JavaScript's, not the API's. A new one goes here; an API field never
// does, it goes in openapi.yml.
var jsBuiltins = strings.Fields(`
	abs addEventListener altKey append assign button confirm createElement
	ctrlKey delete detail dispatchEvent entries filter find flat flatMap focus
	for format fromEntries get getElementById getTime has hidden href includes
	join js json keys length map max meta metaKey notify ok options
	pathname placeholder readOnly setCustomValidity preventDefault push querySelector remove replace
	replaceChildren replaceState round search set setAttribute shiftKey size
	slice some split startsWith stringify target textContent toISOString trim
	whenDefined ceil min parseInt searchParams scrollIntoView
	desktopNotifications enable disable permissions
	activeElement ends isConnected page reset toUpperCase`)

// TestPagesReadDocumentedFields fails when a page reads a property that is
// neither a field openapi.yml documents, a form control of the pages nor a
// browser built-in, such as a field the API no longer answers, which would
// otherwise read undefined and quietly hide what it controls.
func TestPagesReadDocumentedFields(t *testing.T) {
	raw, err := os.ReadFile("openapi.yml")
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	var walk func(any)
	walk = func(x any) {
		switch x := x.(type) {
		case map[string]any:
			for k, v := range x {
				if p, ok := v.(map[string]any); ok && k == "properties" {
					for name := range p {
						known[name] = true
					}
				}
				walk(v)
			}
		case []any:
			for _, v := range x {
				walk(v)
			}
		}
	}
	walk(doc)
	for _, b := range jsBuiltins {
		if known[b] {
			t.Errorf("%s is an API field: take it out of jsBuiltins", b)
		}
		known[b] = true
	}
	// Form controls, read by name from their form, are the page's own.
	pages, _ := filepath.Glob("web/*.html")
	for _, f := range pages {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`\bname="([A-Za-z][\w-]*)"`).FindAllStringSubmatch(string(src), -1) {
			known[m[1]] = true
		}
	}
	read := regexp.MustCompile(`(?:^|[^\w$])[\w$]+\??\.([a-z][A-Za-z0-9]*)\b`)
	files, _ := filepath.Glob("web/*.js")
	if len(files) == 0 {
		t.Fatal("no pages")
	}
	unknown := map[string][]string{}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range read.FindAllStringSubmatch(string(src), -1) {
			if name := m[1]; !known[name] && !slices.Contains(unknown[name], f) {
				unknown[name] = append(unknown[name], f)
			}
		}
	}
	names := make([]string, 0, len(unknown))
	for n := range unknown {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		t.Errorf("%v read .%s, which openapi.yml does not document: a field the API lost, or a built-in for jsBuiltins", unknown[n], n)
	}
}

// A member silences for one of their own groups, found with the catalog's
// picker among the groups they are a member of; the page has no list of its
// own, and the server still checks the group on submit.
func TestSilencesPageOwnGroupPicker(t *testing.T) {
	src, err := os.ReadFile("web/silences.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(src)
	if !strings.Contains(page, `<kigumi-picker source="catalog/entity" kind="group" relation="hasMember:me"><input type="search" name="mygroup"`) {
		t.Error("the member's group is not found with the catalog picker for the groups they belong to")
	}
	if strings.Contains(page, "<datalist") {
		t.Error("the page keeps a datalist of groups")
	}
}
