package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/findings"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/scanfile"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// keptScan is what one tool found, as somebody sent it.
type keptScan struct {
	id                   string // of the next three
	tool, category, path string
	item                 *findings.Item // with one scan
	by                   string
	at                   time.Time
	observed             time.Time // when it was scanned
}

func (k *keptScan) scan() *findings.Scan { return &k.item.Scans[0] }

// replaced is the scan another one took the place of; its zero value is
// none.
type replaced struct {
	findings int
	at       time.Time
}

var categoryRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// about is what a request says of a scan, besides what it is of.
type aboutScan struct {
	category, path string
	kinds          []findings.Kind
	sbom           bool // the file is also the whole list of software
}

// options reads what q says of a scan of an entity or image.
func options(q url.Values) (o aboutScan, no *refusal) {
	bad := func(msg string) (aboutScan, *refusal) {
		return aboutScan{}, refuse(http.StatusBadRequest, "invalid", "bad_request", msg)
	}
	for _, k := range []string{"category", "path", "kinds", "sbom", "branch", "tool"} {
		if len(q[k]) > 1 {
			return bad(k + " is given once")
		}
	}
	if o.category = q.Get("category"); o.category != "" && !categoryRE.MatchString(o.category) {
		return bad("category is up to 64 letters, digits, dots, dashes and underscores")
	}
	if p := q.Get("path"); p != "" {
		if o.path = findings.Path(p); o.path == "" {
			return bad("path is a folder of the repository, from its root, such as services/receipts")
		}
	}
	if k := q.Get("kinds"); k != "" {
		for _, k := range strings.Split(k, ",") {
			if !slices.Contains(findings.Kinds, findings.Kind(k)) {
				return bad("kinds is a list of vulnerability, code, secret and configuration, with commas between them")
			}
			o.kinds = append(o.kinds, findings.Kind(k))
		}
	}
	switch q.Get("sbom") {
	case "", "false":
	case "true":
		o.sbom = true
	default:
		return bad("sbom is true or false")
	}
	return o, nil
}

// admitScan is admit for requests about scans, whose entity can be given as
// repository too.
func (s *server) admitScan(r *http.Request, perms ...string) (sender, *subject, aboutScan, *refusal) {
	q := r.URL.Query()
	o, bad := options(q)
	if repo := q["repository"]; len(repo) > 0 {
		if len(repo) > 1 || q.Has("entity") || q.Has("image") {
			bad = cmp.Or(bad, refuse(http.StatusBadRequest, "invalid", "bad_request", "say what the scan is of: either repository, entity or image, once"))
		}
		ref := repo[0]
		if !strings.Contains(ref, ":") {
			ref = "repository:" + ref
		}
		if !strings.HasPrefix(strings.ToLower(ref), "repository:") {
			bad = cmp.Or(bad, refuse(http.StatusBadRequest, "invalid", "bad_request", "repository is a Repository's ref, such as repository:default/receipts"))
		}
		q.Set("entity", ref)
		r = r.Clone(r.Context())
		r.URL.RawQuery = q.Encode()
	}
	if o.sbom {
		perms = append(perms, s.permSBOM())
	}
	from, sub, no := s.admit(r, perms...)
	if no = cmp.Or(no, bad); no != nil {
		return from, sub, o, no
	}
	return from, sub, o, checkRepository(sub, o, q)
}

// checkRepository refuses what can't be a scan of sub's code.
func checkRepository(sub *subject, o aboutScan, q url.Values) *refusal {
	switch {
	case sub.repo == nil:
		if o.path != "" || q.Get("branch") != "" {
			return refuse(http.StatusBadRequest, "invalid", "bad_request", "path and branch are for a repository")
		}
	case sub.repo.Type != "git":
		return refuse(http.StatusUnprocessableEntity, "invalid", "not_code", sub.name+" holds images or charts, not code; send the scan of each image with image")
	case q.Get("branch") == "":
	case sub.repo.DefaultBranch == "":
		return refuse(http.StatusUnprocessableEntity, "invalid", "other_branch", sub.name+" has no spec.defaultBranch to compare the branch with; add it, or leave branch out")
	case strings.TrimPrefix(q.Get("branch"), "refs/heads/") != sub.repo.DefaultBranch:
		return refuse(http.StatusUnprocessableEntity, "invalid", "other_branch", "only scans of the default branch count, "+sub.repo.DefaultBranch+"; others would mix in what isn't merged yet")
	}
	return nil
}

// handleSendScan takes what a scanner found in an entity or image.
func (s *server) handleSendScan(w http.ResponseWriter, r *http.Request) {
	from, sub, o, no := s.admitScan(r, s.permScan())
	data := map[string]any{}
	if sub != nil {
		data["subject"] = sub.name
	}
	var got *received
	if no == nil {
		got, no = s.receiveScan(w, r, from, sub, o, data)
	}
	if no != nil {
		s.m.uploads.WithLabelValues(typeScan, no.result).Inc()
		s.report(r, s.typeSend(typeScan), sub, no, data)
		s.answer(w, no)
		return
	}
	s.m.uploads.WithLabelValues(typeScan, "kept").Inc()
	s.report(r, s.typeSend(typeScan), sub, nil, data)
	s.events.Publish(events.Event{Type: findings.Changed, Subject: sub.name})
	out := map[string]any{"subject": sub.name}
	list := []any{}
	for i, k := range got.scans {
		x := s.describe(k)
		if b := got.before[i]; !b.at.IsZero() {
			x["replaced"] = map[string]any{"findings": b.findings, "sentAt": b.at.UTC()}
		}
		list = append(list, x)
	}
	out["scans"] = list
	if len(got.notes) > 0 {
		out["notes"] = got.notes
	}
	if got.list != nil {
		out["software"] = len(got.list.contents.Software)
		s.m.uploads.WithLabelValues(typeSBOM, "kept").Inc()
		s.report(r, s.typeSend(typeSBOM), sub, nil, map[string]any{"subject": sub.name, "sha256": data["sha256"], "bytes": data["bytes"], "parts": out["software"]})
		s.events.Publish(events.Event{Type: software.Changed, Subject: sub.name})
	}
	writeJSON(w, http.StatusCreated, out)
}

// received is what was kept of a file.
type received struct {
	scans  []*keptScan
	before []replaced // of each scan
	list   *kept      // the SBOM, when it was asked for
	notes  []string   // what the sender could do better
}

// receiveScan reads the scanner's file in r's body and keeps what it found.
func (s *server) receiveScan(w http.ResponseWriter, r *http.Request, from sender, sub *subject, o aboutScan, data map[string]any) (*received, *refusal) {
	body, release, no := s.body(w, r, from, data)
	if no != nil {
		return nil, no
	}
	defer release()
	file, err := scanfile.Read(body)
	switch {
	case errors.Is(err, scanfile.ErrTooLarge):
		return nil, tooLarge()
	case errors.Is(err, scanfile.ErrNoScan):
		return nil, refuse(http.StatusUnprocessableEntity, "invalid", "no_scan", err.Error()+"; send an SBOM to /sboms")
	case errors.Is(err, scanfile.ErrNoTool):
		return nil, refuse(http.StatusUnprocessableEntity, "invalid", "no_tool", err.Error())
	case err != nil:
		return nil, refuse(http.StatusUnprocessableEntity, "invalid", "unreadable", "the body is "+scanfile.ErrFormat.Error())
	case sub.digest != "" && len(file.Subjects) > 0 && !slices.Contains(file.Subjects, sub.digest):
		return nil, wrongImage(file.Subjects[0])
	case len(file.Scans) > findings.MaxScans:
		return nil, refuse(http.StatusUnprocessableEntity, "invalid", "too_many_scans", "the file has the scans of more than "+strconv.Itoa(findings.MaxScans)+" tools")
	}
	got := &received{}
	if o.sbom {
		if !strings.HasPrefix(file.Format, "CycloneDX-") {
			return nil, refuse(http.StatusUnprocessableEntity, "invalid", "unreadable", "sbom=true is for CycloneDX; other files don't list all the software")
		}
		if got.list, no = s.readSBOM(body, from, sub); no != nil {
			return nil, no
		}
	}
	var tools []string
	found, leftOut, unnamed := 0, 0, 0
	for i := range file.Scans {
		f := &file.Scans[i]
		k, no := s.scanOf(f, from, o, len(file.Scans) == 1)
		if no != nil {
			return nil, no
		}
		if slices.ContainsFunc(got.scans, func(other *keptScan) bool { return other.id == k.id }) {
			return nil, refuse(http.StatusUnprocessableEntity, "invalid", "unreadable", "the file has "+f.Tool+" twice")
		}
		got.scans = append(got.scans, k)
		tools, found, leftOut = append(tools, k.scan().Tool), found+len(k.item.Findings), leftOut+f.LeftOut
		for _, x := range k.item.Findings {
			if x.Kind == findings.Vulnerability && (x.Package == nil || x.Package.Purl == "") {
				unnamed++
			}
		}
		if k.item.Truncated {
			got.notes = append(got.notes, k.scan().Tool+" found more than "+strconv.Itoa(findings.MaxFindings)+" problems; the worst of them are kept")
		}
	}
	data["tools"], data["findings"] = strings.Join(tools, ", "), found
	if leftOut > 0 {
		got.notes = append(got.notes, strconv.Itoa(leftOut)+" results aren't about security and were left out")
	}
	if unnamed > 0 && strings.HasPrefix(file.Format, "SARIF-") {
		got.notes = append(got.notes, strconv.Itoa(unnamed)+" vulnerabilities don't fully name their package; send CycloneDX instead, which does")
	}
	if got.before, no = s.store(r.Context(), sub, got.list, got.scans); no != nil {
		return nil, no
	}
	before, any := 0, false
	for _, b := range got.before {
		before, any = before+b.findings, any || !b.at.IsZero()
	}
	if any {
		data["before"] = before
	}
	return got, nil
}

// scanOf is f as it is kept. What the sender says it looked for adds to what
// the file tells, when it has one tool.
func (s *server) scanOf(f *scanfile.Scan, from sender, o aboutScan, alone bool) (*keptScan, *refusal) {
	kinds := f.Kinds
	if alone || len(kinds) == 0 {
		kinds = append(slices.Clone(kinds), o.kinds...)
	}
	if len(kinds) == 0 {
		return nil, refuse(http.StatusUnprocessableEntity, "invalid", "kinds_unknown", "nothing was found, and the file doesn't tell what "+f.Tool+" looked for; add kinds, such as kinds=vulnerability,secret")
	}
	now := s.now()
	k := &keptScan{tool: strings.ToLower(f.Tool), category: o.category, path: o.path, by: from.sub, at: now, observed: f.At}
	if k.observed.IsZero() || k.observed.After(now) {
		k.observed = now
	}
	k.id = findings.Key(k.tool, k.category, k.path)
	k.item = &findings.Item{
		Scans:    []findings.Scan{{ID: k.id, Tool: f.Tool, ToolVersion: f.Version, Kinds: kinds, ObservedAt: k.observed, Path: o.path, SentBy: from.sub}},
		Findings: f.Findings,
	}
	for i := range k.item.Findings {
		x := &k.item.Findings[i]
		x.Scan = k.id
		if x.Key != "" {
			x.Key = findings.Key(k.id, x.Key) // two tools can find the same
		}
		if x.Location != nil && o.path != "" {
			x.Location = &findings.Location{Path: o.path + "/" + x.Location.Path, Line: x.Location.Line}
		}
	}
	if k.item.Tidy(); len(k.item.Scans) == 0 {
		return nil, refuse(http.StatusUnprocessableEntity, "invalid", "no_tool", scanfile.ErrNoTool.Error())
	}
	return k, nil
}

// scannedSince is when a scan must have been made to count at now.
func (s *server) scannedSince(now time.Time) time.Time {
	return now.AddDate(0, 0, -s.cfg.Load().ScanDays)
}

// describe is a scan as the plugin's own API tells it.
func (s *server) describe(k *keptScan) map[string]any {
	until := k.observed.AddDate(0, 0, s.cfg.Load().ScanDays)
	x := k.scan()
	out := map[string]any{"tool": x.Tool, "kinds": x.Kinds, "findings": len(k.item.Findings), "truncated": k.item.Truncated,
		"observedAt": k.observed.UTC(), "sentBy": k.by, "sentAt": k.at.UTC(), "countsUntil": until.UTC(), "counts": s.now().Before(until)}
	for name, v := range map[string]string{"toolVersion": x.ToolVersion, "category": k.category, "path": k.path} {
		if v != "" {
			out[name] = v
		}
	}
	return out
}

// handleScans tells which scans were sent of an entity, and by whom.
func (s *server) handleScans(w http.ResponseWriter, r *http.Request) {
	_, sub, no := s.about(r, s.permScan())
	if no != nil {
		s.answer(w, no)
		return
	}
	have, err := s.scans(r.Context(), []string{sub.name})
	if err != nil {
		s.answer(w, away("scans can't be read right now; try again"))
		return
	}
	list := []any{}
	for _, k := range have[sub.name] {
		list = append(list, s.describe(k))
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"subject": sub.name, "scans": list})
}

// handleRemoveScan forgets the scans of an entity or image, or one of them.
func (s *server) handleRemoveScan(w http.ResponseWriter, r *http.Request) {
	_, sub, o, no := s.admitScan(r, s.permScan())
	tool := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("tool")))
	if no == nil && tool == "" && (o.category != "" || o.path != "") {
		no = refuse(http.StatusBadRequest, "invalid", "bad_request", "category and path name one scan of a tool: give tool too")
	}
	if no == nil {
		query, args := `DELETE FROM scans WHERE subject = ?`, []any{sub.name}
		if tool != "" {
			query, args = `DELETE FROM scans WHERE subject = ? AND id = ?`, append(args, findings.Key(tool, o.category, o.path))
		}
		n, err := s.db.Exec(r.Context(), query, args...)
		switch {
		case err != nil:
			slog.ErrorContext(r.Context(), "can't remove scans", "err", err)
			no = away("scans can't be removed right now; try again")
		case n == 0:
			no = refuse(http.StatusNotFound, "not_found", "not_found", "no such scan of it was sent")
		}
	}
	data := map[string]any{}
	if sub != nil {
		data["subject"] = sub.name
	}
	if tool != "" && len(tool) <= 200 {
		data["tools"] = tool
	}
	s.report(r, s.typeRemove(typeScan), sub, no, data)
	if no != nil {
		s.answer(w, no)
		return
	}
	s.events.Publish(events.Event{Type: findings.Changed, Subject: sub.name})
	w.WriteHeader(http.StatusNoContent)
}

// scansOfImages answers security-source.v1 for images: one nobody sent a
// scan of is left out.
func (s *server) scansOfImages(ctx context.Context, images []string) (*findings.Answer, error) {
	return s.found(ctx, images, func(name string) (findings.Item, findings.Failure) {
		return findings.Item{Image: name}, findings.Failure{Image: name}
	})
}

// scansOfEntities answers it for entities.
func (s *server) scansOfEntities(ctx context.Context, refs []string) (*findings.Answer, error) {
	return s.found(ctx, refs, func(name string) (findings.Item, findings.Failure) {
		return findings.Item{Entity: name}, findings.Failure{Entity: name}
	})
}

// found puts the scans of each subject that still count together. An image
// doesn't change, but what is known of it does, so its scans get old too.
func (s *server) found(ctx context.Context, subjects []string, of func(name string) (findings.Item, findings.Failure)) (*findings.Answer, error) {
	have, err := s.scans(ctx, subjects)
	if err != nil {
		return nil, err
	}
	since := s.scannedSince(s.now())
	out := &findings.Answer{}
	for _, name := range subjects {
		item, old := of(name)
		for _, k := range have[name] {
			if k.observed.After(since) {
				item.Scans = append(item.Scans, k.item.Scans...)
				item.Findings = append(item.Findings, k.item.Findings...)
				item.Truncated = item.Truncated || k.item.Truncated
			}
		}
		switch {
		case len(item.Scans) > 0:
			out.Items = append(out.Items, item)
		case len(have[name]) > 0:
			old.Reason, old.Message = findings.NotScanned, "It was last scanned more than "+strconv.Itoa(s.cfg.Load().ScanDays)+" days ago. Scan it again."
			out.Failures = append(out.Failures, old)
		}
	}
	return out, nil
}

// scans reads what was sent for subjects, by tool, and notes the day they
// were asked about.
func (s *server) scans(ctx context.Context, subjects []string) (map[string][]*keptScan, error) {
	if s.cfg.Load() == nil {
		return nil, errors.New("not configured yet")
	}
	args := make([]any, len(subjects))
	for i, x := range subjects {
		args[i] = x
	}
	out := map[string][]*keptScan{}
	old := map[string]bool{}
	now := s.now()
	err := s.db.Each(ctx, `SELECT subject, id, tool, category, path, contents, sent_by, sent_at, observed_at, asked_at FROM scans WHERE subject IN (?`+strings.Repeat(", ?", len(subjects)-1)+`) ORDER BY subject, tool, category, path`, args, func(scan func(...any) error) error {
		var name string
		var zipped []byte
		var at, observed, asked int64
		k := &keptScan{item: &findings.Item{}}
		if err := scan(&name, &k.id, &k.tool, &k.category, &k.path, &zipped, &k.by, &at, &observed, &asked); err != nil {
			return err
		}
		if err := unzip(zipped, k.item); err != nil || len(k.item.Scans) != 1 {
			return errors.New("a scan of " + name + " was not kept well") // leaving it out would hide problems
		}
		k.at, k.observed = store.Time(at), store.Time(observed)
		out[name] = append(out[name], k)
		old[name] = old[name] || now.Sub(store.Time(asked)) >= 24*time.Hour
		return nil
	})
	if err != nil {
		return nil, err
	}
	for name, is := range old {
		if !is {
			continue
		}
		if _, err := s.db.Exec(ctx, `UPDATE scans SET asked_at = ? WHERE subject = ?`, store.Nanos(now), name); err != nil {
			return nil, err
		}
	}
	return out, nil
}
