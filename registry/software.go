package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/events"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/imageref"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/sbom"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/software"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/store"
)

// software-source.v1: what software images contain, from the SBOMs kept with
// them in their registry. An image by its digest never changes, so what was
// read is kept, and answered while the registry is away. SBOMs can be added
// later, so it is read again now and then.

//go:embed migrations/*.sql
var softwareFiles embed.FS

var softwareMigrations = store.Of("software", store.MustLoad(softwareFiles, "migrations"))

const (
	// imageReaders is how many images are read at once, and largeSBOM the
	// size from which one is read at a time.
	imageReaders = 4
	largeSBOM    = 4 << 20
	// maxReads is how many images wait to be read here.
	maxReads = 1000
	// imageFor bounds the read of one image.
	imageFor = 3 * time.Minute
	// maxCandidates is how many SBOMs of one image are tried.
	maxCandidates = 10

	// knownFor is how long an image's software is answered before it is
	// looked for again, in case a better SBOM was added.
	knownFor = 7 * 24 * time.Hour
	// retryAfterHour is how long an image without one waits in its first
	// day, as a build's SBOM often follows the image; retryAfterDay later.
	retryAfterHour = time.Hour
	retryAfterDay  = 24 * time.Hour
	// forgetAfter is how long an image nobody asks about is kept.
	forgetAfter = 90 * 24 * time.Hour
)

// waitFor is how long a query waits for images that have to be read. Tests
// change it.
var waitFor = 4 * time.Second

// reads are the images being read, each once however many ask.
type reads struct {
	mu   sync.Mutex
	ctx  context.Context // run's; nil before
	jobs map[string]*readJob

	slots, large chan struct{}
}

type readJob struct {
	done    chan struct{}
	pending bool // someone was told it is being looked up
	got     *keptImage
}

func (r *reads) start(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ctx, r.jobs = ctx, map[string]*readJob{}
	r.slots, r.large = make(chan struct{}, imageReaders), make(chan struct{}, 1)
}

// keptImage is what is known of an image: its contents, or why it can't be
// told.
type keptImage struct {
	reason   software.Reason
	message  string // of a failure that isn't kept
	contents *software.Contents
	first    time.Time
	read     time.Time
	asked    time.Time
}

// due says whether the image is to be read again.
func (k *keptImage) due(now time.Time) bool {
	age := now.Sub(k.read)
	switch {
	case k.contents != nil:
		return age >= knownFor
	case now.Sub(k.first) < 24*time.Hour:
		return age >= retryAfterHour
	}
	return age >= retryAfterDay
}

// softwareOf answers software-source.v1 for images.
func (s *server) softwareOf(ctx context.Context, images []string) (*software.Answer, error) {
	c := s.config()
	if c == nil {
		return nil, errors.New("not configured yet")
	}
	kept, err := s.keptImages(ctx, images)
	if err != nil {
		return nil, err
	}
	jobs := map[string]*readJob{}
	failed := map[string]software.Failure{}
	var ours []string
	for _, img := range images {
		ref, err := imageref.Parse(img)
		if err != nil || ref.Pinned() == "" {
			continue
		}
		reg := c.registryOf(ref.Host)
		if reg == nil {
			continue
		}
		ours = append(ours, img)
		k := kept[img]
		if k != nil && !k.due(s.now()) {
			continue
		}
		if reason, msg := s.unreadable(reg); reason != "" {
			failed[img] = software.Failure{Image: img, Reason: reason, Message: msg}
			continue
		}
		if j := s.readImage(c, reg, ref, img, k); j != nil {
			jobs[img] = j
		} else {
			failed[img] = software.Failure{Image: img, Reason: software.Unavailable, Message: "Many images are being looked up. kigumi gets to this one later."}
		}
	}
	wait := time.NewTimer(waitFor)
	defer wait.Stop()
	over := false
	ans := &software.Answer{}
	for _, img := range ours {
		k := kept[img]
		// What is known is answered at once: the next question gets what
		// this read finds.
		if j := jobs[img]; j != nil && (k == nil || k.contents == nil) {
			if !over {
				select {
				case <-j.done:
				case <-wait.C:
					over = true
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if got := s.reads.take(j); got != nil {
				k = got
			} else {
				ans.Failures = append(ans.Failures, software.Failure{Image: img, Reason: software.Pending})
				continue
			}
		}
		switch f, bad := failed[img]; {
		case k != nil && k.contents != nil:
			one := *k.contents
			one.Image = img
			ans.Items = append(ans.Items, one)
		case bad:
			ans.Failures = append(ans.Failures, f)
		case k != nil:
			ans.Failures = append(ans.Failures, software.Failure{Image: img, Reason: k.reason, Message: cmp.Or(k.message, reasonText[k.reason])})
		}
	}
	return ans, nil
}

// reasonText is what people read of an image whose software can't be told.
var reasonText = map[software.Reason]string{
	software.NoSoftware: "The image has no SBOM in its registry.",
	software.Unreadable: "The image's SBOM is too large, or not in a format kigumi reads.",
	software.Refused:    "kigumi doesn't have access to this image in its registry.",
}

// take is what a job found, nil while it reads: its end is then published.
func (r *reads) take(j *readJob) *keptImage {
	r.mu.Lock()
	defer r.mu.Unlock()
	if j.got == nil {
		j.pending = true
	}
	return j.got
}

// readImage starts reading an image, unless it is being read; nil when too
// many wait. before is what was known of it.
func (s *server) readImage(c *config, reg *registry, ref imageref.Ref, img string, before *keptImage) *readJob {
	r := &s.reads
	r.mu.Lock()
	defer r.mu.Unlock()
	if j := r.jobs[img]; j != nil {
		return j
	}
	if r.ctx == nil || r.ctx.Err() != nil || len(r.jobs) >= maxReads {
		return nil
	}
	j := &readJob{done: make(chan struct{})}
	r.jobs[img] = j
	ctx := r.ctx
	s.bg.Go(func() {
		var got *keptImage
		select {
		case r.slots <- struct{}{}:
			got = s.lookInside(ctx, c, reg, ref, before)
			<-r.slots
		case <-ctx.Done():
			got = &keptImage{reason: software.Unavailable}
		}
		if ctx.Err() == nil && got.message == "" {
			if err := s.keepImage(ctx, img, got); err != nil {
				slog.WarnContext(ctx, "can't keep an image's software", "image", img, "err", err)
			}
		}
		r.mu.Lock()
		j.got = got
		delete(r.jobs, img)
		tell := j.pending || before != nil && got.contents != nil && !reflect.DeepEqual(before.contents, got.contents)
		r.mu.Unlock()
		close(j.done)
		if tell && ctx.Err() == nil {
			s.events.Publish(events.Event{Type: software.Changed, Subject: img})
		}
	})
	return j
}

// lookInside reads an image's software from its registry. What was known
// stays when nothing better is found, as the image is still the same.
func (s *server) lookInside(ctx context.Context, c *config, reg *registry, ref imageref.Ref, before *keptImage) *keptImage {
	ctx, cancel := context.WithTimeout(ctx, imageFor)
	defer cancel()
	now := s.now()
	got := &keptImage{first: now, read: now, asked: now}
	if before != nil {
		got.first = before.first
	}
	client, err := s.clients.get(reg, c.SecretsDir, now)
	if err == nil {
		got.contents, err = s.findSBOM(ctx, client, repoName(reg, ref.Path), ref.Digest)
	}
	switch {
	case errors.Is(err, errUnreadable):
		got.reason = software.Unreadable
	case err != nil:
		slog.WarnContext(ctx, "can't read an image's software", "registry", reg.ID, "image", ref.String(), "err", err)
		var msg string
		// Only what the registry says of the image itself is kept: it may be
		// away for a moment only.
		if got.reason, msg = s.whyNot(reg, err); got.reason == software.Unavailable {
			got.message = msg
		}
	case got.contents == nil:
		got.reason = software.NoSoftware
	}
	s.m.software.WithLabelValues(reg.ID, cmp.Or(string(got.reason), "ok")).Inc()
	if got.contents == nil && before != nil && before.contents != nil {
		got.reason, got.contents = "", before.contents
	}
	return got
}

// errUnreadable is an image whose SBOMs are all too large or in no format
// that is read.
var errUnreadable = errors.New("no SBOM of the image can be read")

// What marks SBOMs, by who writes them.
const (
	buildkitType   = "vnd.docker.reference.type" // attestation-manifest, in an index
	buildkitDigest = "vnd.docker.reference.digest"
	inTotoType     = "in-toto.io/predicate-type"           // on BuildKit's layers
	bundleType     = "dev.sigstore.bundle.predicateType"   // on a Sigstore bundle's manifest
	cosignType     = "predicateType"                       // on the layers of cosign's .att
	bundleMedia    = "application/vnd.dev.sigstore.bundle" // and a version
	harborSBOM     = "application/vnd.goharbor.harbor.sbom.v1"
	createdAt      = "org.opencontainers.image.created"
)

// candidate is a manifest that may hold an SBOM.
type candidate struct {
	ref     string // its digest, or a tag
	created string
}

// findSBOM reads the software of an image, nil when it has no SBOM. The one
// its own build made comes first, then those added to it, the newest first,
// then cosign's older tags.
func (s *server) findSBOM(ctx context.Context, c *ociClient, name, digest string) (*software.Contents, error) {
	m, err := c.manifest(ctx, name, digest)
	if err != nil {
		return nil, err
	}
	about := []string{digest} // what an SBOM can be of
	pl := ""
	var found []candidate
	if m.MediaType == mtOCIIndex || m.MediaType == mtDockerList {
		var one *descriptor
		for i := range m.Manifests {
			d := &m.Manifests[i]
			if d.Platform == nil || d.Platform.OS == "unknown" || d.Annotations[buildkitType] != "" || !sha256RE.MatchString(d.Digest) {
				continue
			}
			if one == nil || d.Platform.String() == "linux/amd64" {
				one = d
			}
		}
		if one != nil {
			pl = one.Platform.String()
			about = append([]string{one.Digest}, about...)
			for _, d := range m.Manifests {
				if d.Annotations[buildkitType] == "attestation-manifest" && d.Annotations[buildkitDigest] == one.Digest {
					found = append(found, candidate{ref: d.Digest})
				}
			}
		}
	} else if m.ArtifactType != "" || m.Config.MediaType != mtOCIConfig && m.Config.MediaType != mtDockerConfig {
		return nil, nil // no image
	}
	t := &trial{s: s, c: c, name: name, about: about}
	if got, err := t.try(ctx, found); got != nil || err != nil {
		return t.contents(got, pl), err
	}
	found = nil
	for _, d := range about {
		refs, err := c.referrers(ctx, name, d)
		if err != nil {
			return nil, err
		}
		for _, r := range refs {
			if holdsSBOM(r) {
				found = append(found, candidate{r.Digest, r.Annotations[createdAt]})
			}
		}
	}
	slices.SortStableFunc(found, func(a, b candidate) int { return strings.Compare(b.created, a.created) })
	for _, d := range about {
		tag := strings.Replace(d, ":", "-", 1)
		found = append(found, candidate{ref: tag + ".att"}, candidate{ref: tag + ".sbom"})
	}
	got, err := t.try(ctx, found)
	if got == nil && err == nil && t.unreadable {
		err = errUnreadable
	}
	return t.contents(got, pl), err
}

// holdsSBOM says whether what refers to an image may be an SBOM.
func holdsSBOM(d descriptor) bool {
	if sbom.MediaType(d.ArtifactType) || d.ArtifactType == harborSBOM {
		return true
	}
	if t := cmp.Or(d.Annotations[bundleType], d.Annotations[inTotoType]); t != "" {
		return sbom.Predicate(t)
	}
	return strings.HasPrefix(d.ArtifactType, bundleMedia)
}

// trial reads candidates until one is an SBOM of the image.
type trial struct {
	s          *server
	c          *ociClient
	name       string
	about      []string
	tried      int
	unreadable bool // there was one, which couldn't be read
}

func (t *trial) try(ctx context.Context, found []candidate) (*sbom.Document, error) {
	for _, f := range found {
		m, err := t.c.manifest(ctx, t.name, f.ref)
		if missing(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, l := range m.Layers {
			if p := cmp.Or(l.Annotations[inTotoType], l.Annotations[cosignType]); p != "" && !sbom.Predicate(p) {
				continue
			}
			if t.tried++; t.tried > maxCandidates {
				return nil, nil
			}
			doc, err := t.read(ctx, l)
			switch {
			case errors.Is(err, sbom.ErrFormat), errors.Is(err, sbom.ErrTooLarge), errors.Is(err, errTooLarge):
				t.unreadable = true
				continue
			case missing(err):
				continue
			case err != nil:
				return nil, err
			}
			// An attestation tells which image it is of: one copied from
			// another says nothing about this.
			if len(doc.Subjects) > 0 && !slices.ContainsFunc(doc.Subjects, func(d string) bool { return slices.Contains(t.about, d) }) {
				continue
			}
			if doc.OS == nil && len(doc.Software) == 0 {
				continue
			}
			return doc, nil
		}
	}
	return nil, nil
}

func (t *trial) read(ctx context.Context, l descriptor) (*sbom.Document, error) {
	if l.Size > sbom.MaxBytes {
		return nil, errTooLarge
	}
	if l.Size > largeSBOM || l.Size <= 0 {
		select {
		case t.s.reads.large <- struct{}{}:
			defer func() { <-t.s.reads.large }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	limit := l.Size
	if limit <= 0 {
		limit = sbom.MaxBytes // its manifest doesn't tell
	}
	b, err := t.c.content(ctx, t.name, l.Digest, limit)
	if err != nil {
		return nil, err
	}
	return sbom.Read(b)
}

// contents is doc as the contract has it.
func (t *trial) contents(doc *sbom.Document, platform string) *software.Contents {
	if doc == nil {
		return nil
	}
	now := t.s.now()
	at := doc.Created
	if at.IsZero() || at.After(now) {
		at = now
	}
	c := &software.Contents{Platform: platform, OS: doc.OS, Software: doc.Software, Method: software.SBOM, Tool: doc.Tool, ObservedAt: at}
	c.Tidy()
	return c
}

// ---- kept ----

// keptImages is what is known of images, by image, and notes that they were
// asked about.
func (s *server) keptImages(ctx context.Context, images []string) (map[string]*keptImage, error) {
	out := map[string]*keptImage{}
	args := make([]any, len(images))
	for i, img := range images {
		args[i] = img
	}
	err := s.db.Each(ctx, `SELECT image, reason, contents, first_at, read_at, asked_at FROM software_images WHERE image IN (?`+strings.Repeat(", ?", len(images)-1)+`)`, args, func(scan func(...any) error) error {
		var img, reason string
		var zipped []byte
		var first, read, asked int64
		if err := scan(&img, &reason, &zipped, &first, &read, &asked); err != nil {
			return err
		}
		k := &keptImage{reason: software.Reason(reason), first: time.Unix(first, 0), read: time.Unix(read, 0), asked: time.Unix(asked, 0)}
		if len(zipped) > 0 {
			c, err := unzip(zipped)
			if err != nil {
				slog.WarnContext(ctx, "reading an image again whose software was not kept well", "image", img, "err", err)
				return nil
			}
			k.contents = c
		}
		out[img] = k
		return nil
	})
	if err != nil {
		return nil, err
	}
	now := s.now()
	for img, k := range out {
		if now.Sub(k.asked) >= 24*time.Hour {
			if _, err := s.db.Exec(ctx, `UPDATE software_images SET asked_at = ? WHERE image = ?`, now.Unix(), img); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func (s *server) keepImage(ctx context.Context, img string, k *keptImage) error {
	zipped := []byte{}
	if k.contents != nil {
		var err error
		if zipped, err = zip(k.contents); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(ctx, `INSERT INTO software_images (image, reason, contents, first_at, read_at, asked_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (image) DO UPDATE SET reason = excluded.reason, contents = excluded.contents, read_at = excluded.read_at, asked_at = excluded.asked_at`,
		img, string(k.reason), zipped, k.first.Unix(), k.read.Unix(), k.asked.Unix())
	return err
}

// forgetSoftware drops images nobody asked about for long, each hour.
func (s *server) forgetSoftware(ctx context.Context) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		if _, err := s.db.Exec(ctx, `DELETE FROM software_images WHERE asked_at < ?`, s.now().Add(-forgetAfter).Unix()); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "can't drop images nobody asks about", "err", err)
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return
		}
	}
}

func zip(c *software.Contents) ([]byte, error) {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	if err := json.NewEncoder(z).Encode(c); err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func unzip(b []byte) (*software.Contents, error) {
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(z)
	if err != nil {
		return nil, err
	}
	var c software.Contents
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	return &c, nil
}
