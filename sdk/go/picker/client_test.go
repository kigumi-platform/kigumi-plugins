package picker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// fakeCore answers as core does for a plugin calling picker.v1.
func fakeCore(t *testing.T) (*Client, *[]*http.Request) {
	t.Helper()
	var seen []*http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r)
		if r.Header.Get("Authorization") != "Bearer tok" {
			WriteError(w, 401, "unauthenticated", "plugin token required")
			return
		}
		switch r.URL.Path {
		case "/_kigumi/pickers":
			WriteJSON(w, 200, map[string]any{"items": []Named{{Name: "region", Source: "regions/regions", Params: map[string][]string{"cloud": {"aws"}}}}})
		case "/_kigumi/cap/picker.v1@regions/pickers":
			WriteJSON(w, 200, Listing{Items: []Picker{{ID: "regions", Label: "Regions"}}})
		case "/_kigumi/cap/picker.v1@regions/pickers/regions/values":
			var items []LookupItem
			for _, v := range r.URL.Query()["value"] {
				if v == "mars-1" {
					items = append(items, Missing(v))
					continue
				}
				items = append(items, Found(Suggestion{Value: v, Label: strings.ToUpper(v)}))
			}
			WriteJSON(w, 200, LookupPage{Items: items})
		case "/_kigumi/cap/picker.v1@regions/pickers/short/values":
			WriteJSON(w, 200, LookupPage{Items: []LookupItem{Missing("other")}})
		case "/_kigumi/cap/picker.v1@regions/pickers/zones/values":
			WriteError(w, 404, "picker_not_found", "no picker zones")
		case "/_kigumi/cap/picker.v1@nolookup/pickers/x/values":
			WriteError(w, 404, "not_found", "no such route")
		case "/_kigumi/cap/picker.v1@ghost/pickers/x/values":
			WriteError(w, 404, "capability_not_found", "ghost does not provide picker.v1")
		case "/_kigumi/cap/picker.v1@hidden/pickers/x/values":
			WriteError(w, 403, "forbidden", "you may not access hidden")
		default:
			WriteError(w, 503, "provider_unavailable", "starting")
		}
	}))
	t.Cleanup(srv.Close)
	return &Client{Core: srv.URL, Token: "tok"}, &seen
}

func TestClientLookup(t *testing.T) {
	c, seen := fakeCore(t)
	ctx := context.Background()
	items, err := c.Lookup(ctx, "tok-alice", "regions/regions", url.Values{"cloud": {"aws"}}, []string{"eu-west-1", "mars-1"})
	if err != nil || len(items) != 2 || items[0].Label != "EU-WEST-1" || items[0].Missing || !items[1].Missing {
		t.Fatalf("items %+v, err %v", items, err)
	}
	r := (*seen)[0]
	if r.Header.Get(IdentityHeader) != "tok-alice" || r.URL.Query().Get("cloud") != "aws" || len(r.URL.Query()["value"]) != 2 {
		t.Errorf("asked %s with %v", r.URL, r.Header)
	}
	for source, want := range map[string]error{
		"regions/zones": ErrNotFound,
		"ghost/x":       ErrNotFound,
		"hidden/x":      ErrNotFound,
		"nolookup/x":    ErrNoLookup,
	} {
		if _, err := c.Lookup(ctx, "tok", source, nil, []string{"a"}); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", source, err, want)
		}
	}
	for _, source := range []string{"regions/short", "down/x"} {
		if _, err := c.Lookup(ctx, "tok", source, nil, []string{"a"}); err == nil || errors.Is(err, ErrNotFound) || errors.Is(err, ErrNoLookup) {
			t.Errorf("%s: %v, want an error that refuses", source, err)
		}
	}
	if _, err := c.Lookup(ctx, "tok", "regions", nil, []string{"a"}); err == nil {
		t.Error("source without an id")
	}
	if _, err := c.Lookup(ctx, "tok", "regions/regions", nil, nil); err == nil {
		t.Error("no values")
	}
	if _, err := (&Client{Core: c.Core, Token: "bad"}).Lookup(ctx, "tok", "regions/regions", nil, []string{"a"}); err == nil {
		t.Error("a bad token answered")
	}
}

func TestClientNamedAndListing(t *testing.T) {
	c, _ := fakeCore(t)
	named, err := c.Named(context.Background(), "tok-alice")
	if err != nil || named["region"].Source != "regions/regions" || named["region"].Params["cloud"][0] != "aws" {
		t.Errorf("named %v, err %v", named, err)
	}
	l, err := c.Listing(context.Background(), "", "regions")
	if err != nil || len(l.Items) != 1 || l.Items[0].ID != "regions" {
		t.Errorf("listing %v, err %v", l, err)
	}
}
