package main

import (
	"encoding/json"
	"net/http"
	"strconv"
)

const (
	badgeCapability = "badge.v1"
	// statusBadgeID is the entity badge of the Deployments tab.
	statusBadgeID = "status"
)

// handleBadges answers badge.v1: for an entity with the Deployments tab,
// whether a deployment of it, or of one of its instances, is going, else
// whether the latest failed, else whether what is live is degraded, as the
// deploy tools the user may see tell. All is well shows nothing. It has
// no global badges.
func (s *server) handleBadges(w http.ResponseWriter, r *http.Request) {
	identity := r.Header.Get("X-Kigumi-Identity")
	if identity == "" || s.core == "" {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "asked without a user, or core's address is not known")
		return
	}
	items := map[string]any{}
	ref := r.URL.Query().Get("entity")
	if ref == "" {
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	e, code, err := s.entity(r.Context(), identity, ref)
	if err != nil {
		writeError(w, code, errorCode(code), err.Error())
		return
	}
	st := s.settings.Load()
	if st == nil || !s.hasTab(r.Context(), st.tab, e) {
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	providers, err := s.providers(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "sources_unavailable", "the deployment sources couldn't be listed")
		return
	}
	targets := append([]string{ref}, e.related("hasInstance")...)
	targets = targets[:min(len(targets), maxInstances+1)]
	answers := make([][]source, len(targets))
	each(len(targets), func(i int) { answers[i] = s.askAll(r.Context(), identity, providers, targets[i], 1) })
	var going, failed, degraded int
	for _, srcs := range answers {
		for _, a := range srcs {
			if !a.shows() {
				continue
			}
			switch latestStatus(a) {
			case "in_progress":
				going++
			case "failed":
				failed++
			}
			var h struct{ Status string }
			if a.Health != nil && json.Unmarshal(a.Health, &h) == nil && h.Status == "degraded" {
				degraded++
			}
		}
	}
	switch {
	case going > 0:
		items[statusBadgeID] = map[string]any{"subject": "Deployment", "icon": "cloud", "text": "In progress", "tone": "info", "label": plural(going, "A deployment is", "deployments are") + " going"}
	case failed > 0:
		items[statusBadgeID] = map[string]any{"subject": "Deployment", "icon": "cloud", "text": "Failed", "tone": "danger", "label": "The latest deployment failed" + where(failed)}
	case degraded > 0:
		items[statusBadgeID] = map[string]any{"subject": "Deployment", "icon": "cloud", "text": "Degraded", "tone": "warning", "label": "Live version is degraded" + where(degraded)}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// latestStatus is the status of a source's newest deployment, "" for none.
func latestStatus(a source) string {
	if len(a.Items) == 0 {
		return ""
	}
	var d struct{ Status string }
	if json.Unmarshal(a.Items[0], &d) != nil {
		return ""
	}
	return d.Status
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return strconv.Itoa(n) + " " + many
}

func where(n int) string {
	if n == 1 {
		return ""
	}
	return " in " + strconv.Itoa(n) + " places"
}
