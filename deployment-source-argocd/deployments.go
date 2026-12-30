package main

import (
	"cmp"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/imageref"
)

const (
	defaultLimit = 20
	maxLimit     = 100
)

// identityHeader carries who a call is for, as core signs it.
const identityHeader = "X-Kigumi-Identity"

// deployment is deployment-source.v1's Deployment.
type deployment struct {
	ID         string     `json:"id"`
	Version    string     `json:"version"`
	Revision   string     `json:"revision,omitempty"`
	Status     string     `json:"status"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	By         string     `json:"by,omitempty"`
	Message    string     `json:"message,omitempty"`
	Images     []ranImage `json:"images,omitempty"`
}

// ranImage is an image a deployment runs.
type ranImage struct {
	Image  string `json:"image"`
	Digest string `json:"digest,omitempty"`
}

// maxImages is the most images of a deployment the contract takes.
const maxImages = 50

// imagesOf are the images a runs, as Argo CD finds them in the cluster.
func imagesOf(a *application) []ranImage {
	var out []ranImage
	for _, s := range a.Status.Summary.Images {
		r, err := imageref.Parse(s)
		if err != nil {
			continue // such as a variable nobody filled in
		}
		i := ranImage{Image: r.Tagged(), Digest: r.Digest}
		if !slices.Contains(out, i) && len(out) < maxImages {
			out = append(out, i)
		}
	}
	return out
}

// answer is deployment-source.v1's Deployments.
type answer struct {
	Source     sourceInfo   `json:"source"`
	Current    *deployment  `json:"current,omitempty"`
	Health     *status      `json:"health,omitempty"`
	Sync       *status      `json:"sync,omitempty"`
	Items      []deployment `json:"items"`
	NextCursor string       `json:"nextCursor,omitempty"`
}

type sourceInfo struct {
	Title string `json:"title"`
	URL   string `json:"url,omitempty"`
}

type status struct {
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

// healthOf is Argo CD's health in the contract's words, with Argo CD's own
// where they say more.
func healthOf(a *application) *status {
	h := a.Status.Health
	out := &status{Status: "unknown", Message: firstLine(h.Message)}
	add := func(s string) {
		if out.Message == "" {
			out.Message = s
		}
	}
	switch h.Status {
	case "Healthy":
		out.Status = "healthy"
	case "Progressing":
		out.Status = "progressing"
	case "Suspended":
		out.Status = "progressing"
		add("Paused")
	case "Degraded":
		out.Status = "degraded"
	case "Missing":
		out.Status = "degraded"
		add("Some resources are missing from the cluster")
	}
	return out
}

// syncOf is whether what is live is what is declared. If not, its message is
// the version nobody synced yet, as with automated sync off; without one,
// the cluster was changed by hand.
func syncOf(a *application, n naming) *status {
	switch a.Status.Sync.Status {
	case "Synced":
		return &status{Status: "synced"}
	case "OutOfSync":
		out := &status{Status: "out_of_sync"}
		last, ok := a.lastSynced()
		if !ok {
			return out
		}
		if v := n.waiting(last, a.declared()); v != "" {
			out.Message = "Not deployed yet: " + v
		}
		return out
	}
	return &status{Status: "unknown"}
}

// waiting is the version declared that is not the last deployed, "" when it
// is. With several sources it can be any of them that moved, such as the
// repository with a chart's values.
func (n naming) waiting(last, declared *synced) string {
	_, was := last.main()
	_, is := declared.main()
	if is == "" {
		return ""
	}
	if v := n.recorded(declared, true); is != was || v != n.recorded(last, true) {
		return v
	}
	if len(declared.Revisions) == len(last.Revisions) {
		for i, rev := range declared.Revisions {
			if rev != "" && rev != last.Revisions[i] {
				return clip(short(rev), maxVersion)
			}
		}
	}
	return ""
}

// declared is what Argo CD last compared the cluster with.
func (a *application) declared() *synced {
	s := &a.Status.Sync
	return &synced{Revision: s.Revision, Revisions: s.Revisions, Source: s.ComparedTo.Source, Sources: s.ComparedTo.Sources}
}

// lastSynced is what was last deployed, false when nothing is known to be.
func (a *application) lastSynced() (*synced, bool) {
	if h := a.Status.History; len(h) > 0 {
		last := slices.MaxFunc(h, func(x, y revisionHistory) int { return cmp.Compare(x.ID, y.ID) })
		return &last.synced, true
	}
	if o := a.Status.OperationState; o != nil && o.Phase == "Succeeded" && o.Operation.Sync != nil {
		return o.synced(), true
	}
	return nil, false
}

// history are a's deployments, newest first, and which is live: Argo CD
// keeps those that succeeded, and the last operation, which may be going or
// have failed.
func history(a *application, n naming) (items []deployment, current *deployment) {
	hist := slices.Clone(a.Status.History)
	slices.SortStableFunc(hist, func(x, y revisionHistory) int { return cmp.Compare(y.ID, x.ID) })
	byImage := false
	if len(hist) > 0 {
		var v string
		v, byImage = n.live(a, &hist[0].synced)
		for i, h := range hist {
			d := deployment{ID: "h" + strconv.FormatInt(h.ID, 10), Status: "succeeded", StartedAt: h.DeployedAt, FinishedAt: &hist[i].DeployedAt, By: h.InitiatedBy.by()}
			if h.DeployStartedAt != nil {
				d.StartedAt = *h.DeployStartedAt
			}
			if d.Version = v; i > 0 {
				d.Version = n.recorded(&h.synced, byImage)
			}
			d.setRevision(&h.synced)
			if i == 0 {
				d.Images = imagesOf(a)
			}
			items = append(items, d)
		}
		live := items[0]
		current = &live
	}
	if d, ok := operation(a, n, byImage); ok {
		switch {
		case d.Status != "succeeded":
			items = append([]deployment{d}, items...)
		case len(hist) == 0:
			// An Application told to keep no history: its last sync is
			// all there is.
			d.Version, _ = n.live(a, a.Status.OperationState.synced())
			d.Images = imagesOf(a)
			items, current = []deployment{d}, &d
		}
	}
	return items, current
}

// setRevision gives d the commit or chart version in full, when the
// version does not say it.
func (d *deployment) setRevision(s *synced) {
	if _, rev := s.main(); rev != d.Version {
		d.Revision = clip(rev, maxRevision)
	}
}

// synced is what the operation syncs: its result once it has one, else
// what was asked for.
func (o *operationState) synced() *synced {
	if r := o.SyncResult; r != nil && (r.Revision != "" || len(r.Revisions) > 0) {
		return r
	}
	return &o.Operation.Sync.synced
}

// operation is a's last operation as a deployment; false when it is none:
// a dry run, or a sync of some resources only, which Argo CD does not keep
// in the history either.
func operation(a *application, n naming, byImage bool) (deployment, bool) {
	o := a.Status.OperationState
	if o == nil || o.Operation.Sync == nil || o.Operation.Sync.DryRun || len(o.Operation.Sync.Resources) > 0 || o.StartedAt.IsZero() {
		return deployment{}, false
	}
	d := deployment{ID: "o" + strconv.FormatInt(o.StartedAt.Unix(), 10), StartedAt: o.StartedAt, By: o.Operation.InitiatedBy.by()}
	switch o.Phase {
	case "Running", "Terminating":
		d.Status, d.Message = "in_progress", firstLine(o.Message) // such as why it tries again
	case "Succeeded":
		d.Status, d.FinishedAt = "succeeded", o.FinishedAt
	case "Failed", "Error":
		d.Status, d.FinishedAt, d.Message = "failed", o.FinishedAt, firstLine(o.Message)
	default:
		return deployment{}, false
	}
	s := o.synced()
	d.Version = n.recorded(s, byImage)
	d.setRevision(s)
	return d, true
}

// cursorRE is a cursor: the id of the last deployment of the page before.
var cursorRE = regexp.MustCompile(`^(?:o[0-9]{1,18}|h([0-9]{1,18}))$`)

// after are the items that follow the one the cursor names, which may be
// gone from Argo CD's history since.
func after(items []deployment, cursor string) ([]deployment, bool) {
	if cursor == "" {
		return items, true
	}
	m := cursorRE.FindStringSubmatch(cursor)
	if m == nil {
		return nil, false
	}
	last, _ := strconv.ParseInt(m[1], 10, 64)
	return slices.DeleteFunc(slices.Clone(items), func(d deployment) bool {
		if d.ID[0] == 'o' {
			return true // it is always first, so on a page before
		}
		id, _ := strconv.ParseInt(d.ID[1:], 10, 64)
		return m[1] != "" && id >= last
	}), true
}

// handleDeployments answers listDeployments: who asks may read the entity
// and hold deployment-source.history.read on it. What Argo CD has is read
// with the plugin's token, and only what a deployment is goes back.
func (s *server) handleDeployments(w http.ResponseWriter, r *http.Request) {
	st := s.settings.Load()
	if st == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "the plugin is not configured yet")
		return
	}
	who := r.Header.Get(identityHeader)
	if who == "" {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "X-Kigumi-Identity is required")
		return
	}
	q := r.URL.Query()
	ref := q.Get("entity")
	if !refRE.MatchString(ref) {
		writeError(w, http.StatusBadRequest, "bad_entity", "entity must be a full ref, kind:namespace/name")
		return
	}
	limit := defaultLimit
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > maxLimit {
			writeError(w, http.StatusBadRequest, "bad_limit", "limit must be 1 to 100")
			return
		}
		limit = n
	}
	cursor := q.Get("cursor")
	if _, ok := after(nil, cursor); !ok {
		writeError(w, http.StatusBadRequest, "bad_cursor", "malformed cursor")
		return
	}
	unavailable := func(err error) {
		slog.WarnContext(r.Context(), "cannot read the entity", "entity", ref, "err", err)
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "the catalog is unavailable right now")
	}
	// The user: whether they may read the entity, and the permission.
	_, err := s.catalog().ReadAs(r.Context(), ref, who)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such entity")
		return
	case err != nil:
		unavailable(err)
		return
	}
	allowed, err := s.permissions().Allowed(r.Context(), who, authz.Check{Permission: permHistory, Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "cannot check a permission", "permission", permHistory, "err", err)
		writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permissions can't be checked right now")
		return
	case !allowed:
		writeError(w, http.StatusForbidden, "forbidden", "you don't have permission to see this entity's deployments ("+permHistory+")")
		return
	}
	// Which Application it is, by the entity as it is now and as the plugin
	// sees it, so the answer is the same whoever asks.
	full, err := s.catalog().ReadAsPlugin(r.Context(), ref)
	switch {
	case isGone(err):
		slog.WarnContext(r.Context(), "this plugin doesn't have permission to read the entity", "entity", ref)
		writeError(w, http.StatusServiceUnavailable, "plugin_not_granted", "this plugin doesn't have permission to read "+ref+": grant its service account, or the plugin, catalog.entity.read")
		return
	case err != nil:
		unavailable(err)
		return
	}
	e, err := entityOf(full)
	if err != nil {
		unavailable(err)
		return
	}
	rl, err := s.ruleFor(r.Context(), st, full)
	if err != nil {
		unavailable(err)
		return
	}
	ans := &answer{Source: sourceInfo{Title: "Argo CD"}, Items: []deployment{}}
	var t *target
	if rl != nil {
		t = s.target(st, rl, e)
	}
	if t == nil {
		writeJSON(w, http.StatusOK, ans)
		return
	}
	ans.Source.Title = t.server.title
	if err := t.server.down(); err != nil {
		slog.WarnContext(r.Context(), "can't answer deployments", "argocd", t.server.id, "entity", ref, "err", err)
		writeError(w, http.StatusServiceUnavailable, "source_unavailable", t.server.title+" isn't responding")
		return
	}
	a, how := t.find()
	if how != found {
		writeJSON(w, http.StatusOK, ans)
		return
	}
	items, current := history(a, t.naming)
	ans.Source.URL, ans.Current = a.url(t.server.public), current
	if current != nil || len(items) > 0 {
		ans.Health, ans.Sync = healthOf(a), syncOf(a, t.naming)
	}
	items, _ = after(items, cursor)
	if len(items) > limit {
		items = items[:limit]
		ans.NextCursor = items[limit-1].ID
	}
	ans.Items = append(ans.Items, items...)
	writeJSON(w, http.StatusOK, ans)
}
