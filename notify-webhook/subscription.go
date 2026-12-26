package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog/observed"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
)

// EventSubscriptions are catalog entities of the kind EventSubscription
// (notify.kigumi), each owned by a group: kigumi's events of the types it
// names go to one of the group's outgoing webhooks as CloudEvents, each only when
// the subscription's service account may read what it is about.

const (
	subscriptionKind = "eventsubscription.notify.kigumi"
	includeHint      = "hint"
	includeEntity    = "entity"
)

var (
	webhookRefRE = regexp.MustCompile(`^` + regexp.QuoteMeta(webhookKind) + `:[^/\s]+/[^/\s]+$`)
	accountRefRE = regexp.MustCompile(`^serviceaccount:[^/\s]+/[^/\s]+$`)
	typeRE       = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)*(\.v[1-9][0-9]*|\.\*)$`)
)

// subscription is an EventSubscription as this plugin uses it.
type subscription struct {
	Ref      string
	Owner    string
	Webhook  string // the outgoing webhook's full ref
	Account  string // the service account's full ref
	Types    []string
	Entities *entitymatch.Match
	Include  string
	Suspend  bool
	Headers  []header // values only: a subscription names no secret
}

// subEntity is the part of an EventSubscription entity read here; ref
// fields come from the catalog as full refs.
type subEntity struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		Owner          string             `json:"owner"`
		Webhook        string             `json:"webhook"`
		ServiceAccount string             `json:"serviceAccount"`
		Types          []string           `json:"types"`
		Entities       *entitymatch.Match `json:"entities"`
		Include        string             `json:"include"`
		Suspend        bool               `json:"suspend"`
		Headers        []header           `json:"headers"`
	} `json:"spec"`
}

func (e *subEntity) ref() string {
	return subscriptionKind + ":" + e.Metadata.Namespace + "/" + e.Metadata.Name
}

// readSubscription checks e on its own: what the catalog's schema says,
// enforced here too.
func readSubscription(e *subEntity) (*subscription, error) {
	sp := e.Spec
	sub := &subscription{Ref: e.ref(), Owner: sp.Owner, Webhook: strings.ToLower(sp.Webhook), Account: strings.ToLower(sp.ServiceAccount),
		Types: sp.Types, Entities: sp.Entities, Include: cmpOr(sp.Include, includeHint), Suspend: sp.Suspend, Headers: sp.Headers}
	switch {
	case !groupRefRE.MatchString(sp.Owner):
		return nil, fmt.Errorf("spec.owner %q is not a group", sp.Owner)
	case !webhookRefRE.MatchString(sub.Webhook):
		return nil, fmt.Errorf("spec.webhook %q is not an outgoing webhook", sp.Webhook)
	case !accountRefRE.MatchString(sub.Account):
		return nil, fmt.Errorf("spec.serviceAccount %q is not a service account", sp.ServiceAccount)
	case len(sp.Types) == 0 || len(sp.Types) > 32:
		return nil, errors.New("spec.types: 1 to 32 event types or prefixes")
	case sub.Include != includeHint && sub.Include != includeEntity:
		return nil, fmt.Errorf("spec.include %q: hint or entity", sp.Include)
	}
	for i, t := range sp.Types {
		if len(t) > 128 || !typeRE.MatchString(t) {
			return nil, fmt.Errorf("spec.types[%d] %q: an event type, such as catalog.entity.changed.v1, or a prefix ending in .*", i, t)
		}
	}
	if len(sp.Headers) > maxHeaders {
		return nil, fmt.Errorf("spec.headers: at most %d", maxHeaders)
	}
	seen := map[string]bool{}
	for i, hd := range sp.Headers {
		switch k := http.CanonicalHeaderKey(hd.Name); {
		case !headerNameRE.MatchString(hd.Name):
			return nil, fmt.Errorf("spec.headers[%d].name %q is not a header name", i, hd.Name)
		case reservedHeaderRE.MatchString(hd.Name):
			return nil, fmt.Errorf("spec.headers[%d].name %s is kigumi's to set", i, hd.Name)
		case seen[k]:
			return nil, fmt.Errorf("spec.headers[%d].name %s is there twice", i, hd.Name)
		case hd.ValueSecret != "":
			return nil, fmt.Errorf("spec.headers[%d]: a subscription's headers are values only; a secret goes in the outgoing webhook, which its owner holds", i)
		case len(hd.Value) > maxHeaderValue || strings.ContainsAny(hd.Value, "\r\n"):
			return nil, fmt.Errorf("spec.headers[%d].value: one line, at most %d characters", i, maxHeaderValue)
		default:
			seen[k] = true
		}
	}
	if sp.Entities != nil {
		if err := sp.Entities.Check(); err != nil {
			return nil, fmt.Errorf("spec.entities: %v", err)
		}
		if sp.Entities.UsesIdentity() {
			return nil, errors.New("spec.entities: me and my-groups select nothing here: the events are for a service account")
		}
	}
	return sub, nil
}

// covers reports whether the subscription takes events of type t.
func (sub *subscription) covers(t string) bool {
	for _, p := range sub.Types {
		if prefix, ok := strings.CutSuffix(p, ".*"); ok && strings.HasPrefix(t, prefix+".") || p == t {
			return true
		}
	}
	return false
}

// newSubscriptionCache holds the catalog's subscriptions, asked again
// after hooksTTL, as the webhooks are.
func newSubscriptionCache(s *server) *catalog.Cache[[]*subscription] {
	return &catalog.Cache[[]*subscription]{What: "event subscriptions", TTL: hooksTTL, Now: func() time.Time { return s.now() }, Fetch: s.fetchSubscriptions}
}

// fetchSubscriptions reads every EventSubscription the catalog has, as the
// plugin, and reports each one's Ready condition.
func (s *server) fetchSubscriptions(ctx context.Context) ([]*subscription, bool, error) {
	list := []*subscription{}
	var all []*subEntity
	complete, err := s.catalog.List(ctx, catalog.Query{Kind: subscriptionKind}, "", func(b json.RawMessage) {
		var e subEntity
		if err := json.Unmarshal(b, &e); err != nil {
			slog.Warn("ignoring an event subscription", "err", err)
			return
		}
		all = append(all, &e)
		sub, err := readSubscription(&e)
		if err != nil {
			slog.Warn("ignoring an event subscription", "ref", e.ref(), "err", err)
			return
		}
		list = append(list, sub)
	})
	if err == nil {
		for _, e := range all {
			s.reportSubscription(ctx, e)
		}
	}
	if err == nil && complete {
		live := map[string]bool{}
		for _, e := range all {
			live[e.ref()] = true
		}
		observed.Only(ctx, s.db, subscriptionKind, live)
	}
	return list, complete, err
}

// problem is what keeps a subscription from sending: a condition reason
// and a message for whoever may read the entity.
type problem struct {
	field, reason, message string
}

// check answers what keeps e from sending, in its context: the outgoing webhook
// there and the owner's to use, the account the owner's and assumable by
// the plugin, its types ones that may leave kigumi, and kigumi.yml letting
// the plugin export events. Nothing secret: whoever may read the entity
// sees it.
func (s *server) check(ctx context.Context, e *subEntity) []problem {
	sub, err := readSubscription(e)
	if err != nil {
		return []problem{{reason: "Invalid", message: err.Error()}}
	}
	var out []problem
	hooks, complete := s.hooks.Load(ctx)
	i := slices.IndexFunc(hooks, func(h *webhook) bool { return h.Ref == sub.Webhook })
	switch {
	case i < 0 && complete:
		out = append(out, problem{"spec.webhook", "WebhookMissing", "There's no outgoing webhook " + sub.Webhook + ", so nothing is sent"})
	case i >= 0 && !slices.Contains(hooks[i].Groups, sub.Owner):
		out = append(out, problem{"spec.webhook", "WebhookNotAllowed", sub.Owner + " can't use outgoing webhook " + sub.Webhook + ": it is " + hooks[i].Groups[0] + "'s, and not shared with it"})
	}
	if p := s.checkAccount(ctx, sub); p != nil {
		out = append(out, *p)
	}
	out = append(out, s.typeProblems(ctx, sub)...)
	if s.exporter != nil && s.exporter.refused.Load() {
		out = append(out, problem{"", "ExportNotAllowed", "kigumi.yml doesn't let " + s.name + " export events (plugins[].exportEvents), so nothing is sent"})
	}
	return append(out, s.headerProblems(ctx, sub)...) // last: sent all the same
}

// headerProblems names sub's headers its outgoing webhook sets itself, which are
// sent with the outgoing webhook's value.
func (s *server) headerProblems(ctx context.Context, sub *subscription) []problem {
	hooks, _ := s.hooks.Load(ctx)
	i := slices.IndexFunc(hooks, func(h *webhook) bool { return h.Ref == sub.Webhook })
	if i < 0 {
		return nil
	}
	var out []problem
	for j, hd := range sub.Headers {
		if slices.ContainsFunc(hooks[i].Headers, func(w header) bool { return strings.EqualFold(w.Name, hd.Name) }) {
			out = append(out, problem{fmt.Sprintf("spec.headers[%d].name", j), "HeaderTaken", "Outgoing webhook " + sub.Webhook + " sets " + hd.Name + " itself, so the outgoing webhook's value is sent"})
		}
	}
	return out
}

// typeProblems names sub's types that cover no type that may leave kigumi;
// none when core can't say now.
func (s *server) typeProblems(ctx context.Context, sub *subscription) []problem {
	types, err := s.types.load(ctx)
	if err != nil {
		return nil
	}
	var out []problem
	for i, t := range sub.Types {
		if !slices.ContainsFunc(types.exportable(), func(x string) bool { return (&subscription{Types: []string{t}}).covers(x) }) {
			out = append(out, problem{fmt.Sprintf("spec.types[%d]", i), "TypeNotExportable", t + " names no event type that may leave kigumi"})
		}
	}
	return out
}

// account is the part of a ServiceAccount entity read here.
type account struct {
	Spec struct {
		Owner       string   `json:"owner"`
		AssumableBy []string `json:"assumableBy"`
	} `json:"spec"`
}

// checkAccount answers whether sub's account is its owner's and names the
// plugin in assumableBy, as core needs it to before the plugin acts as it.
func (s *server) checkAccount(ctx context.Context, sub *subscription) *problem {
	raw, err := s.catalog.ReadAsPlugin(ctx, sub.Account)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		return &problem{"spec.serviceAccount", "AccountNotAssumable", "There's no service account " + sub.Account}
	case err != nil:
		return nil // the catalog can't answer now: nothing to say yet
	}
	var a account
	_ = json.Unmarshal(raw, &a)
	switch {
	case a.Spec.Owner != sub.Owner:
		return &problem{"spec.serviceAccount", "AccountNotOwned", sub.Account + " is " + a.Spec.Owner + "'s: an event subscription sends as an account its owner owns"}
	case !slices.Contains(a.Spec.AssumableBy, s.name):
		return &problem{"spec.serviceAccount", "AccountNotAssumable", sub.Account + "'s assumableBy doesn't name " + s.name + ", so its events can't be checked as it"}
	}
	return nil
}

// reportSubscription reports whether e can send as its Ready condition.
func (s *server) reportSubscription(ctx context.Context, e *subEntity) {
	if s.status == nil || s.config() == nil {
		return
	}
	ps := s.check(ctx, e)
	if len(ps) > 0 && ps[0].reason == "HeaderTaken" && !e.Spec.Suspend {
		// Sent all the same, with the outgoing webhook owner's value.
		s.status.Report(e.ref(), catalog.Condition{Type: catalog.ConditionReady, Status: "True", Reason: "HeaderTaken", Message: clip(ps[0].message, 500), Severity: catalog.SeverityWarning})
		return
	}
	if len(ps) > 0 && ps[0].reason != "HeaderTaken" {
		s.status.Report(e.ref(), catalog.Condition{Type: catalog.ConditionReady, Status: "False", Reason: ps[0].reason, Message: clip(ps[0].message, 500)})
		return
	}
	if e.Spec.Suspend {
		s.status.Report(e.ref(), catalog.Condition{Type: catalog.ConditionReady, Status: "False", Reason: "Suspended", Message: "Suspended: events are not sent or kept", Severity: catalog.SeverityInfo})
		return
	}
	s.status.Report(e.ref(), catalog.Condition{Type: catalog.ConditionReady, Status: "True", Reason: "Configured", Message: "Events of its types are sent"})
}
