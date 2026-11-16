package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

const extensionCapability = "catalog-entity-ui.v1"

// defaultTab is the entities that get the Calendar tab unless the admin
// says others: groups, with the schedules they own and the events about
// them, and schedules, with their own.
var defaultTab = entitymatch.Match{Kinds: []string{"group", "schedule"}}

// extensionsAnswer is an answer to the catalog's extensions call.
type extensionsAnswer struct {
	body     []byte
	etag     string
	withheld bool // the tab is left out: its match has not, which the catalog does not apply
}

// tabAnswers holds the answers for a catalog without and with not, and
// logs once that the tab is withheld.
type tabAnswers struct {
	answers  [2]extensionsAnswer
	withheld sync.Once
}

func newTabAnswers(tab entitymatch.Match) *tabAnswers {
	t := &tabAnswers{}
	for i, withNot := range []bool{false, true} {
		t.answers[i] = extensionsFor(tab, withNot)
	}
	return t
}

// extensionsFor is the catalog-entity-ui.v1 answer: the Calendar tab on the
// entities tab selects, the events about the entity. It brings its own
// document (layer colours, a time grid), so it runs in a frame, never in
// kit mode. withNot says the catalog applies not; one that does not gets no
// tab when tab has a not, which it would ignore.
func extensionsFor(tab entitymatch.Match, withNot bool) extensionsAnswer {
	ans := extensionsAnswer{}
	items := []any{}
	if !withNot && len(tab.Not) > 0 {
		ans.withheld = true
	} else {
		items = append(items, map[string]any{
			"id":        "calendar",
			"title":     "Calendar",
			"placement": "tab",
			"module":    "/assets/tab.js",
			"element":   "calendar-tab",
			"match":     tab,
		})
	}
	b, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(b)
	ans.body, ans.etag = b, `"`+hex.EncodeToString(sum[:8])+`"`
	return ans
}

// handlePresence answers the presence call: the tab declares no presence,
// since a calendar shows its dates even when nothing is on them, so it
// answers for none.
func (s *server) handlePresence(w http.ResponseWriter, r *http.Request) {
	if ref := r.URL.Query().Get("entity"); len(ref) > maxRef || !entityRefRE.MatchString(ref) {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity must be an entity ref in full form, such as group:default/platform")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": map[string]any{}})
}

// handleExtensions answers with no extensions until the plugin is configured.
func (s *server) handleExtensions(w http.ResponseWriter, r *http.Request) {
	st := s.settings.Load()
	if st == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		return
	}
	ans := st.tab.answers[0]
	if entitymatch.Supports(r, "not") {
		ans = st.tab.answers[1]
	}
	if ans.withheld {
		st.tab.withheld.Do(func() {
			slog.WarnContext(r.Context(), "Calendar tab left out: entityTab.match has not, which the catalog does not apply; upgrade the catalog")
		})
	}
	h := w.Header()
	h.Set("Vary", entitymatch.Header)
	h.Set("ETag", ans.etag)
	if r.Header.Get("If-None-Match") == ans.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", "application/json")
	w.Write(ans.body)
}
