package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	speccatalog "kigumi.sadman.xyz/kigumi/spec/catalog"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/audit"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/imageref"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/sbom"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
)

// An SBOM comes from outside and nothing in it is trusted. Who sends it, for
// what, and how often is checked before any of it is read. It is read with
// limits (sdk/go/sbom), only names, versions and paths of it are kept, and
// nothing in it is fetched, run or written to a file.

const (
	bodyFor   = time.Minute      // the longest an upload may take to arrive
	waitSlot  = 10 * time.Second // the longest one waits for its turn
	maxSkew   = time.Hour        // how far ahead a build's clock may be
	fullRetry = 3600             // seconds, when there is no room
)

// results are how an upload can go, for the metric.
var results = []string{"kept", "forbidden", "not_found", "invalid", "too_large", "wrong_image", "rate_limited", "full", "unavailable"}

// refusal is why a request isn't done.
type refusal struct {
	status        int
	result        string // one of results
	code, message string
	retry         int // seconds; 0 for no use trying again
}

func (r *refusal) Error() string { return r.message }

func refuse(status int, result, code, message string) *refusal {
	return &refusal{status: status, result: result, code: code, message: message}
}

func away(message string) *refusal {
	return &refusal{http.StatusServiceUnavailable, "unavailable", "unavailable", message, 30}
}

// subject is what an SBOM is of.
type subject struct {
	name string // the entity's ref, or the image with its digest
	// place is the entity, or the image without its digest.
	place  string
	digest string // of an image
	// entity is who has a say in it: the entity itself, or the Repository
	// the image is in, "" for an image in none.
	entity string
}

// sender is who sends a request.
type sender struct{ token, sub string }

// handleSend takes the SBOM of an entity or image.
func (s *server) handleSend(w http.ResponseWriter, r *http.Request) {
	from, sub, no := s.admit(r)
	var sent *kept
	data := map[string]any{}
	if sub != nil {
		data["subject"] = sub.name
	}
	if no == nil {
		sent, no = s.receive(w, r, from, sub, data)
	}
	if no != nil {
		s.m.uploads.WithLabelValues(no.result).Inc()
		s.report(r, s.typeSend(), sub, no, data)
		s.answer(w, no)
		return
	}
	s.m.uploads.WithLabelValues("kept").Inc()
	s.report(r, s.typeSend(), sub, nil, data)
	s.events.Publish(events.Event{Type: software.Changed, Subject: sub.name})
	out := map[string]any{"subject": sub.name, "software": len(sent.contents.Software), "observedAt": sent.contents.ObservedAt.UTC(), "truncated": sent.contents.Truncated}
	if sub.digest == "" {
		out["countsUntil"] = s.countsUntil(sent)
	}
	writeJSON(w, http.StatusCreated, out)
}

// handleRemove forgets what was sent for an entity or image.
func (s *server) handleRemove(w http.ResponseWriter, r *http.Request) {
	_, sub, no := s.admit(r)
	if no == nil {
		n, err := s.db.Exec(r.Context(), `DELETE FROM sboms WHERE subject = ?`, sub.name)
		switch {
		case err != nil:
			slog.ErrorContext(r.Context(), "can't remove an SBOM", "err", err)
			no = away("SBOMs can't be removed right now; try again")
		case n == 0:
			no = refuse(http.StatusNotFound, "not_found", "not_found", "no SBOM of it was sent")
		}
	}
	var data map[string]any
	if sub != nil {
		data = map[string]any{"subject": sub.name}
	}
	s.report(r, s.typeRemove(), sub, no, data)
	if no != nil {
		s.answer(w, no)
		return
	}
	s.events.Publish(events.Event{Type: software.Changed, Subject: sub.name})
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) answer(w http.ResponseWriter, no *refusal) {
	if no.retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(no.retry))
	}
	writeError(w, no.status, no.code, no.message)
}

// admit answers who sends r and what it is about, once they may.
func (s *server) admit(r *http.Request) (sender, *subject, *refusal) {
	from, no := s.sender(r)
	if no != nil {
		return from, nil, no
	}
	c := s.cfg.Load()
	if wait := s.limits.Take(r.Context(), from.sub, 1, c.UploadsPerMinute); wait > 0 {
		no := refuse(http.StatusTooManyRequests, "rate_limited", "rate_limited", "more than "+strconv.Itoa(c.UploadsPerMinute)+" requests a minute from "+from.sub+"; try again later")
		no.retry = int(wait.Seconds()) + 1
		return from, nil, no
	}
	sub, no := s.subject(r.Context(), r.URL.Query(), from)
	return from, sub, no
}

// subject reads what a request is about and checks that from may send its
// SBOM. The subject is answered with a refusal too, once it is known.
func (s *server) subject(ctx context.Context, q url.Values, from sender) (*subject, *refusal) {
	entity, image := q.Get("entity"), q.Get("image")
	if (entity == "") == (image == "") || len(q["entity"]) > 1 || len(q["image"]) > 1 {
		return nil, refuse(http.StatusBadRequest, "invalid", "bad_request", "say what the SBOM is of: either entity or image, once")
	}
	if entity != "" {
		return s.entity(ctx, entity, from)
	}
	ref, err := imageref.Parse(image)
	if err != nil || ref.Digest == "" || len(ref.Pinned()) > 600 {
		return nil, refuse(http.StatusBadRequest, "invalid", "bad_request", "image is an image with its digest, such as ghcr.io/acme/receipts@sha256:...; a tag can move to another image")
	}
	return s.image(ctx, ref, from)
}

func (s *server) entity(ctx context.Context, ref string, from sender) (*subject, *refusal) {
	full, err := speccatalog.ParseRef(ref, "component")
	if err != nil || len(full) > 512 {
		return nil, refuse(http.StatusBadRequest, "invalid", "bad_request", "entity is an entity's ref, such as component:default/receipts")
	}
	sub := &subject{name: full, place: full, entity: full}
	switch _, err := s.catalog.ReadAs(ctx, full, from.token); {
	case errors.Is(err, catalog.ErrNotFound):
		return sub, refuse(http.StatusNotFound, "not_found", "not_found", full+" isn't in the catalog, or "+from.sub+" can't read it")
	case err != nil:
		slog.WarnContext(ctx, "can't read the entity of an SBOM", "entity", full, "err", err)
		return sub, away("the catalog can't be read right now; try again")
	}
	ok, no := s.may(ctx, from, []string{full})
	if no == nil && !ok {
		no = refuse(http.StatusForbidden, "forbidden", "forbidden", from.sub+" needs "+s.permSBOM()+" on "+full)
	}
	return sub, no
}

// image checks the Repositories that have the image. The plugin looks them
// up itself, so that one the sender can't read still counts: a team that
// lists another's image as its own gets no say in it.
func (s *server) image(ctx context.Context, ref imageref.Ref, from sender) (*subject, *refusal) {
	sub := &subject{name: ref.Pinned(), place: ref.Name(), digest: ref.Digest}
	every, err := s.authz.Allowed(ctx, from.token, authz.Check{Permission: s.permImage()})
	if err != nil {
		slog.WarnContext(ctx, "can't check a permission", "err", err)
		return sub, away("permissions can't be checked right now; try again")
	}
	if every {
		return sub, nil
	}
	found, err := s.catalog.LookupRepository(ctx, "oci://"+ref.Name(), nil, "")
	var ce *catalog.Error
	switch {
	case errors.As(err, &ce) && (ce.Status == http.StatusNotFound || ce.Status == http.StatusBadRequest): // none has it
		found = &catalog.RepositoryLookup{Complete: true}
	case errors.As(err, &ce) && ce.Code == "not_complete":
		return sub, away("the catalog is still being read; try again")
	case err != nil:
		slog.WarnContext(ctx, "can't look up an image's Repository", "image", sub.place, "err", err)
		return sub, away("the catalog can't be read right now; try again")
	case !found.Complete:
		return sub, away("the catalog is still being read; try again")
	}
	var repos []string
	for _, raw := range found.Repositories {
		var e struct {
			Metadata struct{ Namespace, Name string }
		}
		if json.Unmarshal(raw, &e) == nil && e.Metadata.Name != "" {
			repos = append(repos, "repository:"+e.Metadata.Namespace+"/"+e.Metadata.Name)
		}
	}
	slices.Sort(repos)
	ok, no := false, (*refusal)(nil)
	if len(repos) > 0 {
		ok, no = s.may(ctx, from, repos)
	}
	switch {
	case no != nil:
		return sub, no
	case !ok:
		// The same whether there is a Repository: which there are is not for
		// everyone to know.
		return sub, refuse(http.StatusForbidden, "forbidden", "forbidden", from.sub+" needs "+s.permSBOM()+" on every Repository in the catalog that has "+sub.place+", or "+s.permImage())
	}
	sub.entity = repos[0]
	return sub, nil
}

// may says whether from may send SBOMs about all of refs.
func (s *server) may(ctx context.Context, from sender, refs []string) (bool, *refusal) {
	var checks []authz.Check
	for _, ref := range refs {
		checks = append(checks, authz.Check{Permission: s.permSBOM(), Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
	}
	allowed, err := s.authz.AllowedBatch(ctx, from.token, checks)
	if err != nil {
		slog.WarnContext(ctx, "can't check a permission", "err", err)
		return false, away("permissions can't be checked right now; try again")
	}
	return !slices.Contains(allowed, false), nil
}

// receive reads the SBOM in r's body and keeps what it has.
func (s *server) receive(w http.ResponseWriter, r *http.Request, from sender, sub *subject, data map[string]any) (*kept, *refusal) {
	tooLarge := refuse(http.StatusRequestEntityTooLarge, "too_large", "too_large", "the SBOM is over "+strconv.Itoa(sbom.MaxBytes>>20)+" MiB")
	if r.ContentLength > sbom.MaxBytes {
		return nil, tooLarge
	}
	release, no := s.slots.take(r.Context(), from.sub)
	if no != nil {
		return nil, no
	}
	defer release()
	// A sender that stalls gives its place to the next.
	if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(bodyFor)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		slog.WarnContext(r.Context(), "can't limit how long an upload takes", "err", err)
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, sbom.MaxBytes))
	var over *http.MaxBytesError
	switch {
	case errors.As(err, &over):
		return nil, tooLarge
	case err != nil:
		return nil, refuse(http.StatusBadRequest, "invalid", "bad_request", "the SBOM didn't arrive whole within "+bodyFor.String())
	}
	sum := sha256.Sum256(body)
	data["sha256"], data["bytes"] = hex.EncodeToString(sum[:]), len(body)
	doc, err := sbom.Read(body)
	switch {
	case errors.Is(err, sbom.ErrTooLarge):
		return nil, tooLarge
	case err != nil:
		return nil, refuse(http.StatusUnprocessableEntity, "invalid", "unreadable", "the body is "+sbom.ErrFormat.Error())
	case doc.OS == nil && len(doc.Software) == 0:
		return nil, refuse(http.StatusUnprocessableEntity, "invalid", "empty", "the SBOM has no software in it")
	case sub.digest != "" && len(doc.Subjects) > 0 && !slices.Contains(doc.Subjects, sub.digest):
		return nil, refuse(http.StatusUnprocessableEntity, "wrong_image", "wrong_image", "the attestation is about another image")
	}
	now := s.now()
	c := &software.Contents{OS: doc.OS, Software: doc.Software, Method: software.SBOM, Tool: doc.Tool, ObservedAt: doc.Created, SentBy: from.sub}
	if c.ObservedAt.IsZero() || c.ObservedAt.After(now.Add(maxSkew)) {
		c.ObservedAt = now
	}
	c.Tidy()
	data["parts"] = len(c.Software)
	k := &kept{contents: c, by: from.sub, at: now}
	switch err := s.keep(r.Context(), sub, k); {
	case errors.Is(err, errListTooLarge):
		return nil, refuse(http.StatusRequestEntityTooLarge, "too_large", "too_large", "the list of its software is over "+strconv.Itoa(maxList>>20)+" MiB, compressed")
	case errors.Is(err, errPlaceFull):
		no := refuse(http.StatusTooManyRequests, "full", "full", "the SBOMs of "+sub.place+" take all the room they may; remove some, or ask an administrator for more")
		no.retry = fullRetry
		return nil, no
	case errors.Is(err, errFull):
		slog.ErrorContext(r.Context(), "the software lists take all of maxKeptBytes; refusing more")
		no := away("there is no room for more SBOMs; ask an administrator for more")
		no.result, no.code, no.retry = "full", "full", fullRetry
		return nil, no
	case err != nil:
		slog.ErrorContext(r.Context(), "can't keep an SBOM", "err", err)
		return nil, away("the SBOM can't be kept right now; try again")
	}
	return k, nil
}

// report puts r in the audit trail.
func (s *server) report(r *http.Request, typ string, sub *subject, no *refusal, data map[string]any) {
	ev := audit.Event{Type: typ, Outcome: audit.Success, Data: data}
	if no != nil {
		ev.Outcome, ev.Reason = audit.Failure, no.code
		if no.status == http.StatusForbidden || no.status == http.StatusUnauthorized {
			ev.Outcome = audit.Denied
		}
	}
	if sub != nil {
		if kind, rest, ok := strings.Cut(sub.entity, ":"); ok {
			ns, name, _ := strings.Cut(rest, "/")
			ev.Resource = &audit.Resource{Type: "catalog-entity", Kind: kind, Namespace: ns, Name: name}
		}
	}
	s.audit.Report(r.Context(), r, ev)
}

// slots are the uploads read at a time.
type slots struct {
	all chan struct{}
	mu  sync.Mutex
	of  map[string]int // by sender
}

// take waits for a slot and answers how to give it back.
func (l *slots) take(ctx context.Context, sub string) (release func(), no *refusal) {
	busy := away("many SBOMs are being read; try again")
	busy.retry = 5
	l.mu.Lock()
	if l.of[sub] >= uploadsPerSender {
		l.mu.Unlock()
		no := refuse(http.StatusTooManyRequests, "rate_limited", "rate_limited", "send at most "+strconv.Itoa(uploadsPerSender)+" SBOMs at once")
		no.retry = 5
		return nil, no
	}
	l.of[sub]++
	l.mu.Unlock()
	back := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.of[sub]--; l.of[sub] == 0 {
			delete(l.of, sub)
		}
	}
	t := time.NewTimer(waitSlot)
	defer t.Stop()
	select {
	case l.all <- struct{}{}:
		return func() { <-l.all; back() }, nil
	case <-t.C:
	case <-ctx.Done():
	}
	back()
	return nil, busy
}
