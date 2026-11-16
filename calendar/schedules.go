package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi/spec/schedule"
)

// The plugin's own layers are the catalog's Schedule entities, one layer
// for each schedule type, read as the viewer and expanded with
// spec/schedule, as notification policies read them. A plugin cannot
// provide and use a capability, so these are not a calendar-source.v1
// provider of their own; they answer the same way.

const (
	scheduleKind = "schedule"
	// untypedLayer holds the schedules without a type.
	untypedLayer = "other"
)

// typeColors are the colors of the usual schedule types; the page picks
// one for others.
var typeColors = map[string]string{
	"holidays":       "red",
	"business-hours": "green",
	"maintenance":    "orange",
	"freeze":         "purple",
	"on-call":        "teal",
	untypedLayer:     "gray",
}

// scheduleEntity is the part of a Schedule entity used here.
type scheduleEntity struct {
	Metadata struct {
		Name        string `json:"name"`
		Namespace   string `json:"namespace"`
		Title       string `json:"title"`
		Description string `json:"description"`
	} `json:"metadata"`
	Spec      map[string]any `json:"spec"`
	Relations []struct {
		Type      string `json:"type"`
		TargetRef string `json:"targetRef"`
	} `json:"relations"`
}

func (e *scheduleEntity) ref() string {
	return scheduleKind + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
}

func (e *scheduleEntity) title() string {
	if t := clean(e.Metadata.Title, maxTitle); t != "" {
		return t
	}
	return e.Metadata.Name
}

// about reports whether the schedule is about ref: it is the schedule, or
// relates to it, such as the group that owns it.
func (e *scheduleEntity) about(ref string) bool {
	if e.ref() == ref {
		return true
	}
	for _, r := range e.Relations {
		if r.TargetRef == ref {
			return true
		}
	}
	return false
}

// scheduleAnswer answers the viewer's schedules for w as a source does:
// a layer for each type among all they may read, and the events of those
// about entity, or of all when entity is empty. Schedules the catalog
// finds wrong are left out; it shows why.
func (s *server) scheduleAnswer(ctx context.Context, raw string, w window, entity string) (*answer, error) {
	a := &answer{Layers: []layer{}, Events: []event{}}
	types := map[string]bool{}
	complete, err := s.catalog.List(ctx, catalog.Query{Kind: scheduleKind}, raw, func(b json.RawMessage) {
		var e scheduleEntity
		if json.Unmarshal(b, &e) != nil {
			return
		}
		sc, err := schedule.Parse(e.Spec)
		if err != nil {
			return
		}
		id := sc.Type()
		if id == "" {
			id = untypedLayer
		}
		if !types[id] {
			types[id] = true
			a.Layers = append(a.Layers, layer{ID: id, Title: typeTitle(id), Color: typeColors[id]})
		}
		if entity == "" || e.about(entity) {
			a.Events = append(a.Events, scheduleEvents(&e, sc, id, w)...)
		}
	})
	switch {
	case errors.Is(err, catalog.ErrNoCatalog):
		return nil, errors.New("no catalog is installed")
	case err != nil:
		return nil, err
	}
	a.Complete = complete
	return a, nil
}

// typeTitle names a layer of schedules of type t: holidays is Holidays,
// business-hours Business hours.
func typeTitle(t string) string {
	if t == untypedLayer {
		return "Other schedules"
	}
	return strings.ToUpper(t[:1]) + strings.ReplaceAll(t[1:], "-", " ")
}

// scheduleEvents answers when sc is active in w, as events of layer. Whole
// days are its dates in its zone, so it asks for whole days, and a period
// cut at w's edge keeps its dates, and times keep their own start and end;
// check then leaves out the times that end before w or start after it.
func scheduleEvents(e *scheduleEntity, sc *schedule.Schedule, layer string, w window) []event {
	loc := sc.Location()
	day := func(t time.Time) time.Time {
		t = t.In(loc)
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
	}
	from, to := day(w.from), day(w.to)
	if to.Before(w.to) {
		to = to.AddDate(0, 0, 1)
	}
	ref, name := e.ref(), e.title()
	var out []event
	for _, sp := range sc.Spans(from, to) {
		ev := event{Layer: layer, Title: name, AllDay: sp.AllDay, Entity: ref}
		if t := clean(sp.Title, maxTitle); t != "" {
			ev.Title, ev.Description = t, name
		}
		if sp.AllDay {
			ev.Start, ev.End = sp.Start.Format(dateLayout), sp.End.Format(dateLayout)
		} else {
			ev.Start, ev.End = sp.Start.Format(time.RFC3339), sp.End.Format(time.RFC3339)
		}
		ev.ID = ref + "@" + ev.Start
		out = append(out, ev)
	}
	return out
}
