package picker_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/picker"
)

type region struct{ cloud, id, name, country string }

var regions = []region{
	{"aws", "eu-west-1", "Europe (Ireland)", "Ireland"},
	{"aws", "eu-central-1", "Europe (Frankfurt)", "Germany"},
	{"aws", "us-east-1", "US East (N. Virginia)", "United States"},
	{"gcp", "europe-west1", "Belgium", "Belgium"},
	{"gcp", "us-east1", "South Carolina", "United States"},
}

func (r region) suggestion() picker.Suggestion {
	return picker.Suggestion{
		Value:       r.cloud + "/" + r.id,
		Label:       r.name,
		Description: r.cloud + "/" + r.id,
		Group:       strings.ToUpper(r.cloud),
		Detail:      []picker.Detail{{Label: "Country", Value: r.country}},
	}
}

// rank is how well r matches what the user typed: 0 when its name or its
// id starts with it, 1 when it is anywhere in them, -1 when it is not.
func (r region) rank(q string) int {
	name := strings.ToLower(r.name)
	switch {
	case strings.HasPrefix(name, q) || strings.HasPrefix(r.id, q):
		return 0
	case strings.Contains(name+" "+r.cloud+"/"+r.id, q):
		return 1
	}
	return -1
}

func regionsProvider() http.Handler {
	mux := http.NewServeMux()
	const base = "/_kigumi/cap/picker.v1/pickers"

	mux.HandleFunc("GET "+base, func(w http.ResponseWriter, r *http.Request) {
		picker.WriteJSON(w, http.StatusOK, picker.Listing{Items: []picker.Picker{{
			ID: "regions", Label: "Cloud region",
			Params: []picker.Param{{Name: "cloud", Description: "aws or gcp", Multiple: true}},
		}}})
	})

	// which reads the parameters a call has besides its own, and the cloud
	// they narrow it to; none means every cloud.
	which := func(w http.ResponseWriter, params map[string][]string) ([]string, bool) {
		for name := range params {
			if name != "cloud" {
				picker.WriteError(w, http.StatusBadRequest, "bad_param", "the picker takes no parameter "+strconv.Quote(name))
				return nil, false
			}
		}
		var clouds []string
		for _, v := range params["cloud"] {
			clouds = append(clouds, strings.Split(v, ",")...)
		}
		return clouds, true
	}

	mux.HandleFunc("GET "+base+"/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "regions" {
			picker.WriteError(w, http.StatusNotFound, "picker_not_found", "no such picker")
			return
		}
		if _, ok := picker.RequireIdentity(w, r); !ok {
			return
		}
		req, err := picker.ParseSuggest(r)
		if err != nil {
			picker.Reject(w, err)
			return
		}
		clouds, ok := which(w, req.Params)
		if !ok {
			return
		}
		// The cursor is how many matches the earlier pages took.
		skip, _ := strconv.Atoi(req.Cursor)
		var matches []region
		for rank := 0; rank <= 1; rank++ {
			for _, g := range regions {
				if g.rank(strings.ToLower(req.Q)) == rank && (clouds == nil || slices.Contains(clouds, g.cloud)) {
					matches = append(matches, g)
				}
			}
		}
		page := picker.SuggestPage{}
		for _, g := range matches[min(skip, len(matches)):min(skip+req.Limit, len(matches))] {
			page.Items = append(page.Items, g.suggestion())
		}
		if skip+req.Limit < len(matches) {
			page.NextCursor = strconv.Itoa(skip + req.Limit)
		}
		picker.WriteAnswer(w, page)
	})

	mux.HandleFunc("GET "+base+"/{id}/values", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "regions" {
			picker.WriteError(w, http.StatusNotFound, "picker_not_found", "no such picker")
			return
		}
		if _, ok := picker.RequireIdentity(w, r); !ok {
			return
		}
		req, err := picker.ParseLookup(r)
		if err != nil {
			picker.Reject(w, err)
			return
		}
		page := picker.LookupPage{}
		for _, v := range req.Values {
			item := picker.Missing(v)
			for _, g := range regions {
				if g.cloud+"/"+g.id == v {
					item = picker.Found(g.suggestion())
				}
			}
			page.Items = append(page.Items, item)
		}
		picker.WriteAnswer(w, page)
	})
	return mux
}

func get(h http.Handler, path string) {
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set(picker.IdentityHeader, "a user's token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	fmt.Print(rec.Code, " ", rec.Body.String())
}

func Example() {
	h := regionsProvider()
	const base = "/_kigumi/cap/picker.v1/pickers/regions"

	// What starts with the typed text comes before what only has it inside.
	get(h, base+"?q=e&limit=2")
	get(h, base+"?q=e&limit=2&cursor=2")
	// A value that is there is named; one that is not is missing.
	get(h, base+"/values?value=gcp/us-east1&value=aws/mars-1")
	// A parameter the picker does not have is the caller's mistake.
	get(h, base+"?region=eu")

	// Output:
	// 200 {"items":[{"value":"aws/eu-west-1","label":"Europe (Ireland)","description":"aws/eu-west-1","group":"AWS","detail":[{"label":"Country","value":"Ireland"}]},{"value":"aws/eu-central-1","label":"Europe (Frankfurt)","description":"aws/eu-central-1","group":"AWS","detail":[{"label":"Country","value":"Germany"}]}],"nextCursor":"2"}
	// 200 {"items":[{"value":"gcp/europe-west1","label":"Belgium","description":"gcp/europe-west1","group":"GCP","detail":[{"label":"Country","value":"Belgium"}]},{"value":"aws/us-east-1","label":"US East (N. Virginia)","description":"aws/us-east-1","group":"AWS","detail":[{"label":"Country","value":"United States"}]}],"nextCursor":"4"}
	// 200 {"items":[{"value":"gcp/us-east1","label":"South Carolina","description":"gcp/us-east1","group":"GCP","detail":[{"label":"Country","value":"United States"}]},{"value":"aws/mars-1","missing":true}]}
	// 400 {"error":{"code":"bad_param","message":"the picker takes no parameter \"region\""}}
}
