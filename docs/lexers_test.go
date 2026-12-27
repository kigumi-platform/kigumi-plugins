package main

import (
	"html"
	"regexp"
	"strings"
	"testing"
)

func TestDiagramHighlight(t *testing.T) {
	tags := regexp.MustCompile(`</?span[^>]*>`)
	for _, tc := range []struct {
		lang, code string
		want       []string // group:text
	}{
		{"mermaid", "flowchart TB\n    %% why\n    a([\"<b>A</b>\"]):::core -->|yes| b-c[Plain words]\n    a -.-> d & e\n    classDef core fill:#3b82f62e,stroke-width:2px\n",
			[]string{"keyword:flowchart", "constant:TB", "comment:%% why", `string:"<b>A</b>"`, "type:core", "keyword:-->", "string:yes", "string:Plain words", "keyword:-.->", "keyword:classDef", "attribute:fill", "number:#3b82f62e"}},
		{"mermaid", "sequenceDiagram\n    participant k0 as kigumi-0\n    b->>k0: open a page\n    k0-->>b: done\n    Note over b,k0: later\n",
			[]string{"keyword:participant", "keyword:as", "string:kigumi-0", "keyword:->>", "string:open a page", "keyword:-->>", "keyword:Note"}},
		{"mermaid", "erDiagram\n    TEAM ||--o{ SERVICE : owns\n", []string{"keyword:||--o{", "string:owns"}},
		{"mermaid", "pie title Runs\n    \"ok\" : 8\n", []string{"keyword:pie", "string:Runs", "number:8"}},
		{"mermaid", "flowchart LR\n    a[broken --> \n", []string{"keyword:-->"}},
		{"d2", "# why\npayments: Payments {shape: queue}\ndb.style.opacity: 0.4\npayments -> receipts-db: writes\nnote: |md\n  # Hi\n|\n",
			[]string{"comment:# why", "tag:payments", "string:Payments ", "attribute:shape", "string:queue", "constant:0.4", "keyword:->", "tag:receipts-db", "string:writes"}},
	} {
		got := highlight(lexerFor(tc.lang), tc.code)
		for _, w := range tc.want {
			group, text, _ := strings.Cut(w, ":")
			if span := `<span class="k-hl-` + group + `">` + html.EscapeString(text) + `</span>`; !strings.Contains(got, span) {
				t.Errorf("%s: no %s in\n%s", tc.lang, span, got)
			}
		}
		// The page draws and copies the diagram from this text.
		if plain := html.UnescapeString(tags.ReplaceAllString(got, "")); plain != tc.code {
			t.Errorf("%s: highlighting changed the source to %q", tc.lang, plain)
		}
	}
}
