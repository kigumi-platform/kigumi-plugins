# Write a picker

A plugin can suggest its own things, such as `github/repos`, by providing [`picker.v1`](../../kigumi/spec/capabilities/picker.v1/openapi.yml). Pages and Workflows can then use it at once.

For a fixed list, you don't need a plugin: use [picker-static](../picker-static/README.md). If you are new to plugins, read [Writing a plugin](../../kigumi/docs/plugin-development.md) first.

## The manifest

<!-- test: sdk/go/picker manifest -->
```yaml
apiVersion: kigumi/v1
name: regions
version: 0.1.0
description: Cloud regions, for forms that take one
provides: [picker.v1]
```

Pages use it as `source="regions/regions"`: the plugin's name, then the picker's `id`. If kigumi.yml gives the plugin another name, the source changes too. Operators can also give it a [short name](pickers.md#named-pickers).

## What to answer

Core calls these under `/_kigumi/cap/picker.v1`, with your plugin's token, and the user's `X-Kigumi-Identity`:

| Operation | Answer |
|---|---|
| `GET /pickers` | The pickers you have, each with an `id`, a `label` and its `params`. |
| `GET /pickers/{id}?q=&limit=&cursor=` | Suggestions for the text `q`, best first. |
| `GET /pickers/{id}/values?value=...` | The names of values. Optional, but [worth having](#name-values). |

**Declare every parameter,** and `multiple` for one that takes several values. Core leaves out a named picker with a parameter you didn't declare.

### Suggest

<!-- test: sdk/go/picker suggest -->
```json
{
  "items": [
    {
      "value": "aws/eu-west-1",
      "label": "Europe (Ireland)",
      "description": "aws/eu-west-1",
      "group": "AWS",
      "badges": [{"label": "default", "tone": "info"}],
      "detail": [{"label": "Country", "value": "Ireland"}],
      "href": "https://aws.amazon.com/about-aws/global-infrastructure/regions_az/"
    },
    {"value": "aws/eu-north-1", "label": "Europe (Stockholm)", "disabled": "not enabled for this account"}
  ],
  "nextCursor": "2"
}
```

- **`limit`** is 10 when left out, and at most 50.
- **An empty `q`** asks for the first suggestions.
- **`nextCursor`** is for more matches. It can be anything: the caller sends it back as `cursor`, with the same `q` and parameters.

A suggestion needs a `value`, which the field takes, and a `label`. The rest is optional:

| Field | What it is |
|---|---|
| `description` | A second line. |
| `group` | The heading to list it under. |
| `badges` | Short labels with a `tone`. Always text. |
| `detail` | Facts for the preview card. |
| `href` | Where to open it. |
| `disabled` | Why it can't be picked. It is still listed. |
| `search` | For a row that is a group, such as a folder: what to search for to see what is in it. Choosing the row does that. Set `disabled` too. |
| `problems` | How many problems it has. |
| `limited` | `true`: the user can only find it, not read it. Send only what finding shows. |
| `starred` | `true`: the user starred it. List these first. |

The contract has the limits of each. A picker in the listing can also have a `createHref`, a path or an http(s) URL where people can make a new one.

### Name values

`lookup` turns stored values into names. Without it, people see raw values, and Workflow fields can't use your picker.

<!-- test: sdk/go/picker lookup -->
```json
{"items": [{"value": "aws/eu-west-1", "label": "Europe (Ireland)"}, {"value": "aws/mars-1", "missing": true}]}
```

Answer 1 to 50 values, in the order asked. **A value that doesn't exist and one the user can't see are both `missing`.** Otherwise your answer tells people that something hidden exists.

### Depend on other fields

To [narrow your answer by other fields](pickers.md#depend-on-other-fields), declare a parameter `values`. You then get `values=NAME=value` for each. When you need one that is empty, answer no rows, and say which:

<!-- test: sdk/go/picker notice -->
```json
{"items": [], "waiting": ["TEAM"], "notice": "Choose TEAM first"}
```

A form shows "Choose Team first", with its own name for the field. `notice` is for callers without a form, at most 256 characters.

### Errors

<!-- test: sdk/go/picker error -->
```json
{"error": {"code": "bad_param", "message": "limit must be an integer from 1 to 50"}}
```

| Status | When |
|---|---|
| `400 bad_param` | A parameter you don't declare, or a bad value. |
| `401` | No user. |
| `404 picker_not_found` | No such picker, or one the user can't know about. |
| `503` | You can't answer now. |

## Show only what the user can see

A picker answers for one user. If different people see different things, verify their token with the SDK's [`identity`](../sdk/docs/security.md#identity), and ask your own sources as that user.

To show things they can see but not use, check permissions for a whole page at once, and set `disabled`. In Go, `picker.Reasons` gives each row its text.

## In Go

[`sdk/go/picker`](../sdk/docs/providing.md#picker) has the types, the limits, the request parsing and the errors. This whole provider ranks matches at the start of a name first, pages, and takes a `cloud` parameter:

<!-- test: sdk/go/picker example_test.go -->
```go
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
```

## In another language

The contract is plain HTTP. This is the same list with Node's own `http` module:

<!-- test: sdk/go/picker node -->
```js
// A picker.v1 provider of cloud regions. It leaves out the plugin protocol's
// manifest, health and bearer token, which a real plugin serves.
const http = require("node:http");

const regions = [
  { value: "aws/eu-west-1", label: "Europe (Ireland)", cloud: "aws", country: "Ireland" },
  { value: "aws/eu-central-1", label: "Europe (Frankfurt)", cloud: "aws", country: "Germany" },
  { value: "aws/us-east-1", label: "US East (N. Virginia)", cloud: "aws", country: "United States" },
  { value: "gcp/europe-west1", label: "Belgium", cloud: "gcp", country: "Belgium" },
  { value: "gcp/us-east1", label: "South Carolina", cloud: "gcp", country: "United States" },
];

const send = (res, status, body) => {
  res.writeHead(status, { "content-type": "application/json", "cache-control": "no-store" });
  res.end(JSON.stringify(body));
};
const fail = (res, status, code, message) => send(res, status, { error: { code, message } });

const suggestion = (r) => ({
  value: r.value,
  label: r.label,
  description: r.value,
  group: r.cloud.toUpperCase(),
  detail: [{ label: "Country", value: r.country }],
});

// rank is 0 when the label or the value starts with what was typed, 1 when it
// is anywhere in them, and -1 when it is not.
const rank = (r, q) => {
  const label = r.label.toLowerCase();
  const id = r.value.split("/")[1];
  if (label.startsWith(q) || id.startsWith(q)) return 0;
  return (label + " " + r.value).includes(q) ? 1 : -1;
};

http
  .createServer((req, res) => {
    const url = new URL(req.url, "http://localhost");
    const m = url.pathname.match(/^\/_kigumi\/cap\/picker\.v1\/pickers(?:\/([^/]+)(\/values)?)?$/);
    if (req.method !== "GET" || !m) return fail(res, 404, "not_found", "no such endpoint");
    const [, id, values] = m;
    if (!id) return send(res, 200, { items: [{ id: "regions", label: "Cloud region", params: [] }] });
    if (id !== "regions") return fail(res, 404, "picker_not_found", "no such picker");
    // Calls are made for a user: the provider suggests what they may see.
    if (!req.headers["x-kigumi-identity"]) return fail(res, 401, "unauthenticated", "picker calls are made for a user");

    if (values) {
      const asked = url.searchParams.getAll("value");
      if (asked.length < 1 || asked.length > 50 || asked.some((v) => v === "" || v.length > 512)) {
        return fail(res, 400, "bad_param", "give from 1 to 50 values, each up to 512 characters");
      }
      return send(res, 200, {
        items: asked.map((v) => {
          const r = regions.find((r) => r.value === v);
          return r ? suggestion(r) : { value: v, missing: true };
        }),
      });
    }

    // The picker has no parameters, and no paging: it answers a page of
    // limit matches and no nextCursor.
    for (const name of url.searchParams.keys()) {
      if (!["q", "limit", "cursor"].includes(name)) return fail(res, 400, "bad_param", `the picker takes no parameter "${name}"`);
    }
    const q = (url.searchParams.get("q") ?? "").toLowerCase();
    const limit = Number(url.searchParams.get("limit") ?? 10);
    if (q.length > 256 || !Number.isInteger(limit) || limit < 1 || limit > 50) {
      return fail(res, 400, "bad_param", "q is up to 256 characters and limit from 1 to 50");
    }
    const items = regions
      .map((r) => [r, rank(r, q)])
      .filter(([, score]) => score >= 0)
      .sort((a, b) => a[1] - b[1])
      .slice(0, limit)
      .map(([r]) => suggestion(r));
    send(res, 200, { items });
  })
  .listen(Number(process.env.PORT ?? 8080));
```
