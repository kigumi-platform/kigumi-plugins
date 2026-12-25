package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// What a CDEvent is, as cdevents.v1 takes it (CDEvents spec.md), and how
// one becomes kigumi's event.

const (
	maxEvents = 100
	// The window an event's timestamp must be in: a day back, and a little
	// ahead, for clocks. Duplicates are told for as long (keepFor).
	maxAge   = 24 * time.Hour
	maxAhead = 5 * time.Minute
	// keepFor is how long events are kept: none can be sent again once it
	// is forgotten.
	keepFor   = maxAge + maxAhead
	typesBase = "cdevents."
)

// Statuses of one event, cdevents.v1's Results.
const (
	statusAccepted    = "accepted"
	statusDuplicate   = "duplicate"
	statusUnmatched   = "unmatched"
	statusForbidden   = "forbidden"
	statusInvalid     = "invalid"
	statusUnsupported = "unsupported_type"
	statusTooOld      = "too_old"
)

// eventTypes are cdevents.v1's types: the CDEvents subject and predicate
// each is made from.
var eventTypes = []string{
	"pipelinerun.finished",
	"taskrun.finished",
	"change.merged",
	"artifact.published",
	"service.deployed",
	"testsuiterun.finished",
	"incident.detected",
	"incident.resolved",
}

// kigumiType is the cdevents.v1 type of one of eventTypes.
func kigumiType(t string) string { return typesBase + t + ".v1" }

var (
	cdTypeRE      = regexp.MustCompile(`^dev\.cdevents\.([a-z]+)\.([a-z]+)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$`)
	specVersionRE = regexp.MustCompile(`^0\.[345]\.(0|[1-9][0-9]*)$`)
)

// cdevent is a CDEvent as sent; raw is all of it, for the rules'
// expressions.
type cdevent struct {
	Context struct {
		SpecVersion string `json:"specversion"`
		ID          string `json:"id"`
		Source      string `json:"source"`
		Type        string `json:"type"`
		Timestamp   string `json:"timestamp"`
		ChainID     string `json:"chainId"`
	} `json:"context"`
	Subject struct {
		ID      string          `json:"id"`
		Source  string          `json:"source"`
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	} `json:"subject"`
	CustomData json.RawMessage `json:"customData"`

	raw map[string]any
	// entity is a CloudEvents extension's kigumientity, for tools that set
	// extensions but not customData.
	entity string
	// entityFrom is what named the entity, for messages: an incoming
	// webhook's mapping rather than customData.
	entityFrom string
}

// eventData is cdevents.v1's data of every type.
type eventData struct {
	CDEvent struct {
		Type        string `json:"type"`
		SpecVersion string `json:"specVersion"`
		ID          string `json:"id"`
		Source      string `json:"source"`
		Timestamp   string `json:"timestamp"`
		ChainID     string `json:"chainId,omitempty"`
	} `json:"cdevent"`
	Subject struct {
		ID      string          `json:"id"`
		Source  string          `json:"source,omitempty"`
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content,omitempty"`
	} `json:"subject"`
	Outcome     string `json:"outcome,omitempty"`
	Name        string `json:"name,omitempty"`
	URL         string `json:"url,omitempty"`
	Repository  string `json:"repository,omitempty"`
	ArtifactID  string `json:"artifactId,omitempty"`
	Environment string `json:"environment,omitempty"`
	Description string `json:"description,omitempty"`
	SentBy      string `json:"sentBy"`
	Via         string `json:"via,omitempty"`
}

// errBody is a body that is no CDEvent, CloudEvent or list of them.
var errBody = errors.New("bad body")

// readEvents reads the CDEvents of a body, in any form cdevents.v1 takes.
// One that can't be read at all is an item with err set, so the others
// still go.
type item struct {
	ev  *cdevent
	err string
}

func readEvents(h http.Header, body []byte) (items []item, batch bool, err error) {
	mt, _, _ := mime.ParseMediaType(h.Get("Content-Type"))
	var raws []json.RawMessage
	var cloud bool
	switch {
	case h.Get("Ce-Specversion") != "":
		// Binary mode: the CDEvent is the body, the CloudEvent's
		// attributes are headers.
		it := readCDEvent(body)
		if it.ev != nil {
			if t := h.Get("Ce-Type"); t != "" && t != it.ev.Context.Type {
				it = item{err: "ce-type and context.type differ"}
			} else {
				it.ev.entity = h.Get("Ce-Kigumientity")
			}
		}
		return []item{it}, false, nil
	case mt == "application/cloudevents+json":
		raws, cloud = []json.RawMessage{body}, true
	case mt == "application/cloudevents-batch+json":
		batch = true
		if err := json.Unmarshal(body, &raws); err != nil {
			return nil, false, errBody
		}
		cloud = true
	case mt == "application/json" || mt == "":
		var probe struct {
			Events      []json.RawMessage `json:"events"`
			SpecVersion string            `json:"specversion"`
		}
		if err := json.Unmarshal(body, &probe); err != nil {
			return nil, false, errBody
		}
		switch {
		case probe.Events != nil:
			raws, batch = probe.Events, true
		case probe.SpecVersion != "":
			raws, cloud = []json.RawMessage{body}, true // a structured CloudEvent sent as JSON
		default:
			raws = []json.RawMessage{body}
		}
	default:
		return nil, false, errBody
	}
	if len(raws) == 0 {
		return nil, false, errBody
	}
	if len(raws) > maxEvents {
		return nil, false, errTooMany
	}
	out := make([]item, len(raws))
	for i, raw := range raws {
		if !cloud {
			out[i] = readCDEvent(raw)
			continue
		}
		var ce struct {
			SpecVersion string          `json:"specversion"`
			Type        string          `json:"type"`
			Data        json.RawMessage `json:"data"`
			Entity      string          `json:"kigumientity"`
		}
		if err := json.Unmarshal(raw, &ce); err != nil || ce.SpecVersion != "1.0" || len(ce.Data) == 0 {
			out[i] = item{err: "not a CloudEvent 1.0 with a CDEvent as data"}
			continue
		}
		out[i] = readCDEvent(ce.Data)
		if out[i].ev != nil {
			if ce.Type != out[i].ev.Context.Type {
				out[i] = item{err: "the CloudEvent's type and context.type differ"}
				continue
			}
			out[i].ev.entity = ce.Entity
		}
	}
	return out, batch, nil
}

var errTooMany = fmt.Errorf("at most %d events at once", maxEvents)

func readCDEvent(raw []byte) item {
	var e cdevent
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&e); err != nil {
		return item{err: "not a CDEvent: " + err.Error()}
	}
	if err := json.Unmarshal(raw, &e.raw); err != nil {
		return item{err: "not a CDEvent: an object is wanted"}
	}
	return item{ev: &e}
}

// check answers what keeps e from being taken, as a status and message,
// and its cdevents.v1 type when nothing does.
func (e *cdevent) check(now time.Time) (typ, status, msg string) {
	c, sb := &e.Context, &e.Subject
	switch {
	case c.ID == "" || len(c.ID) > 256:
		return "", statusInvalid, "context.id: 1 to 256 characters"
	case c.Source == "" || len(c.Source) > 1024:
		return "", statusInvalid, "context.source: 1 to 1024 characters"
	case len(c.SpecVersion) > 32 || !specVersionRE.MatchString(c.SpecVersion):
		return "", statusUnsupported, fmt.Sprintf("context.specversion %q: 0.3, 0.4 or 0.5 are taken", clip(c.SpecVersion, 32))
	case sb.ID == "" || len(sb.ID) > 512 || len(sb.Source) > 1024 || len(sb.Type) > 64:
		return "", statusInvalid, "subject: an id of 1 to 512 characters, source up to 1024 and type up to 64"
	case len(sb.Content) > 0 && bytes.TrimSpace(sb.Content)[0] != '{':
		return "", statusInvalid, "subject.content: an object"
	}
	m := cdTypeRE.FindStringSubmatch(c.Type)
	if m == nil || len(c.Type) > 256 {
		return "", statusUnsupported, fmt.Sprintf("context.type %q: a dev.cdevents type, such as dev.cdevents.pipelinerun.finished.0.2.0", clip(c.Type, 256))
	}
	short := m[1] + "." + m[2]
	if !contains(eventTypes, short) {
		return "", statusUnsupported, "context.type: " + short + " isn't taken; cdevents.v1 takes " + strings.Join(eventTypes, ", ")
	}
	ts, err := time.Parse(time.RFC3339Nano, c.Timestamp)
	switch {
	case err != nil:
		return "", statusInvalid, "context.timestamp: an RFC 3339 time"
	case now.Sub(ts) > maxAge || ts.Sub(now) > maxAhead:
		return "", statusTooOld, "context.timestamp: within the last day, and at most 5 minutes ahead"
	}
	return kigumiType(short), "", ""
}

// data is e as cdevents.v1's data, sent by sentBy, through via.
func (e *cdevent) data(sentBy, via string) eventData {
	var d eventData
	c := &e.Context
	d.CDEvent.Type, d.CDEvent.SpecVersion, d.CDEvent.ID, d.CDEvent.Source, d.CDEvent.Timestamp = c.Type, c.SpecVersion, c.ID, c.Source, c.Timestamp
	d.CDEvent.ChainID = clip(c.ChainID, 256)
	d.Subject.ID, d.Subject.Source, d.Subject.Type, d.Subject.Content = e.Subject.ID, e.Subject.Source, cmpOr(e.Subject.Type, "unknown"), e.Subject.Content
	var content map[string]any
	_ = json.Unmarshal(e.Subject.Content, &content)
	// A reference, such as {id, source}, is told by its id, but a
	// repository by its source, which is its URL.
	str := func(n int, keys ...string) string {
		for _, k := range keys {
			v := content[k]
			if o, ok := v.(map[string]any); ok {
				if v = cmpOrAny(o["id"], o["source"]); k == "repository" {
					v = cmpOrAny(o["source"], o["id"])
				}
			}
			if s, ok := v.(string); ok && s != "" {
				return clip(s, n)
			}
		}
		return ""
	}
	d.Outcome = str(32, "outcome")
	d.Name = str(256, "pipelineName", "taskName", "testSuite")
	d.URL = str(2048, "url", "uri")
	d.Repository = str(1024, "repository")
	d.ArtifactID = str(1024, "artifactId")
	d.Environment = str(512, "environment")
	d.Description = str(2048, "description")
	d.SentBy, d.Via = sentBy, via
	return d
}

// customEntity is the entity e names itself: customData.kigumiEntity, else
// its CloudEvent's kigumientity.
func (e *cdevent) customEntity() string {
	var cd struct {
		Entity string `json:"kigumiEntity"`
	}
	if len(e.CustomData) > 0 && json.Unmarshal(e.CustomData, &cd) == nil && cd.Entity != "" {
		return cd.Entity
	}
	return e.entity
}

// key is what a duplicate is told by: the tool's source and the event's id
// and type, from one sender about one entity. The source and id are the
// sender's to choose, so they alone would let one team's tool pass its
// event off as another's, whose own would then be the duplicate.
func (e *cdevent) key(sentBy, via, entity string) string {
	return digest(sentBy, via, entity, e.Context.Type, e.Context.Source, e.Context.ID)
}

// digest is parts as one short string, different for different parts.
func digest(parts ...string) string {
	b, _ := json.Marshal(parts)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func cmpOrAny(a, b any) any {
	if s, ok := a.(string); ok && s != "" {
		return a
	}
	return b
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
