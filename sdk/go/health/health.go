// Package health answers a plugin's GET /_kigumi/health with its
// conditions, as Kubernetes' status conditions: each an aspect of the
// plugin's state, such as Configured or SourcesSynced, True, False or
// Unknown, with a reason for programs, a message for people and when it
// last changed. Core polls the answer every 2 seconds: 200 means ready for
// traffic, any other answer alive but not ready, and no answer at all, for
// three polls, a hung plugin it restarts. Admins see the conditions on
// core's status page and in kigumi plugins status.
//
// A plugin keeps one Conditions, sets each condition when it changes, or
// as it answers, and writes the answer with Write:
//
//	func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
//		s.health.SetConfigured(s.cfg.Load() != nil)
//		s.health.Write(w)
//	}
//
// Every plugin reports Configured, and a condition for each thing outside
// it that it depends on or loads, so an admin sees why it is not well:
// SourceSynced for a fetch, PoliciesLoaded for what it read, DaguReachable
// for a service it calls. A plugin with nothing more, which only serves
// pages, reports Configured alone. Which conditions gate traffic is
// ReadyWhen's: one about a service that is away while the plugin still
// serves, such as a mail server, is for admins only.
//
// A False condition is an Error by default: alerts and health
// notifications tell admins of it. SetSeverity makes one a Warning, or Info
// for one that is no problem, such as an optional provider away, which
// neither tells of nor counts against readiness.
//
// Answer quickly, without the locks your work holds: an answer that does
// not come is a hang.
package health

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sync"
	"time"
)

// The status values of a condition.
const (
	True    = "True"
	False   = "False"
	Unknown = "Unknown"
)

// Condition is one aspect of the plugin's state.
type Condition struct {
	// Type is CamelCase, such as Configured or SourcesSynced.
	Type string `json:"type"`
	// Status is True, False or Unknown.
	Status string `json:"status"`
	// Reason is a CamelCase word for programs, such as WaitingForSources.
	Reason string `json:"reason,omitempty"`
	// Message is a sentence for people.
	Message string `json:"message,omitempty"`
	// LastTransitionTime is when Status last changed.
	LastTransitionTime time.Time `json:"lastTransitionTime"`
	// Severity is how bad being False is: Error ("", the default),
	// Warning or Info. SetSeverity sets it.
	Severity string `json:"severity,omitempty"`
}

// The severities of a False condition, as entity-status.v1's.
const (
	SeverityError   = "Error"
	SeverityWarning = "Warning"
	SeverityInfo    = "Info"
)

// MaxConditions is the most core keeps; Set past it panics.
const MaxConditions = 16

var camel = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,63}$`)

// Conditions are the plugin's conditions. The zero value is ready to use
// and safe for concurrent use.
type Conditions struct {
	mu    sync.Mutex
	list  []Condition // in the order first set
	sev   map[string]string
	now   func() time.Time
	ready func([]Condition) bool
	own   bool
}

// SetOwnRecords says whether this replica keeps its records where no other
// replica sees them, as in a SQLite file. Core then uses one replica of the
// plugin only. store's SetCondition calls it.
func (c *Conditions) SetOwnRecords(own bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.own = own
}

// SetReady replaces the rule Write answers 200 by: by default, when no
// condition is False, but for those of SeverityInfo. A condition that does not gate traffic, such as one
// that some optional provider is away, is better left out of the rule
// than set True.
func (c *Conditions) SetReady(ready func([]Condition) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ready = ready
}

// ReadyWhen makes Write answer 200 only when each of types is set and
// True; the other conditions are for admins only.
func (c *Conditions) ReadyWhen(types ...string) {
	c.SetReady(func(l []Condition) bool {
		for _, t := range types {
			if !slices.ContainsFunc(l, func(x Condition) bool { return x.Type == t && x.Status == True }) {
				return false
			}
		}
		return true
	})
}

// Configured is the condition every plugin reports: whether it has its
// config from core, which core pushes before it waits for the plugin to be
// ready. SetConfigured sets it.
const Configured = "Configured"

// SetConfigured sets Configured: True once the plugin has a config it
// took, even while it still loads what the config names, else False. Core
// sends the config again and again to a plugin that is neither ready nor
// Configured, so one that reports its load here would start it over
// each time: give the load a condition of its own.
func (c *Conditions) SetConfigured(ok bool) {
	if ok {
		c.Set(Configured, true, "Configured", "")
		return
	}
	c.Set(Configured, false, "WaitingForConfig", "Waiting for its config from core")
}

// SetResult sets condition typ from how the latest try of something went,
// such as a fetch: True with okReason when err is nil, else False with
// failReason and err's text, for admins. Before a first try, set it
// Unknown with SetStatus.
func (c *Conditions) SetResult(typ string, err error, okReason, failReason string) {
	if err == nil {
		c.Set(typ, true, okReason, "")
		return
	}
	c.Set(typ, false, failReason, err.Error())
}

// ReadyWhenTried makes Write answer 200 when Configured is True and each
// of types has been tried, True or False but not Unknown: a source that
// serves what it has, its problems included, once its first fetch ended,
// and not before, so its consumers do not take a source still loading as
// empty. Any other condition is for admins only.
func (c *Conditions) ReadyWhenTried(types ...string) {
	c.SetReady(func(l []Condition) bool {
		if !slices.ContainsFunc(l, func(x Condition) bool { return x.Type == Configured && x.Status == True }) {
			return false
		}
		for _, t := range types {
			if !slices.ContainsFunc(l, func(x Condition) bool { return x.Type == t && x.Status != Unknown }) {
				return false
			}
		}
		return true
	})
}

// Set sets condition typ to True when ok, else False, with reason and
// message. Its LastTransitionTime moves only when its status changes. Set
// panics on a type or reason core would drop: neither is data.
func (c *Conditions) Set(typ string, ok bool, reason, message string) {
	st := False
	if ok {
		st = True
	}
	c.SetStatus(typ, st, reason, message)
}

// SetStatus sets condition typ to status, one of True, False and Unknown.
func (c *Conditions) SetStatus(typ, status, reason, message string) {
	if !camel.MatchString(typ) || reason != "" && !camel.MatchString(reason) {
		panic("health: condition type and reason must be CamelCase: " + typ + " " + reason)
	}
	if status != True && status != False && status != Unknown {
		panic("health: condition status must be True, False or Unknown: " + status)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	i := slices.IndexFunc(c.list, func(x Condition) bool { return x.Type == typ })
	if i < 0 {
		if len(c.list) == MaxConditions {
			panic("health: more than 16 conditions")
		}
		c.list = append(c.list, Condition{Type: typ, LastTransitionTime: now().UTC()})
		i = len(c.list) - 1
	}
	x := &c.list[i]
	if x.Status != "" && x.Status != status {
		x.LastTransitionTime = now().UTC()
	}
	x.Status, x.Reason, x.Message, x.Severity = status, reason, message, c.sev[typ]
}

// SetSeverity says how bad condition typ being False is, from now on:
// SeverityError (the default), SeverityWarning or SeverityInfo. It is the
// type's, kept as its status changes; set it once, as the plugin starts.
func (c *Conditions) SetSeverity(typ, severity string) {
	if !camel.MatchString(typ) {
		panic("health: condition type must be CamelCase: " + typ)
	}
	switch severity {
	case SeverityError:
		severity = ""
	case SeverityWarning, SeverityInfo:
	default:
		panic("health: severity must be Error, Warning or Info: " + severity)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sev == nil {
		c.sev = map[string]string{}
	}
	c.sev[typ] = severity
	if i := slices.IndexFunc(c.list, func(x Condition) bool { return x.Type == typ }); i >= 0 {
		c.list[i].Severity = severity
	}
}

// Remove drops condition typ.
func (c *Conditions) Remove(typ string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.list = slices.DeleteFunc(c.list, func(x Condition) bool { return x.Type == typ })
}

// Get returns condition typ and whether it is set.
func (c *Conditions) Get(typ string) (Condition, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	i := slices.IndexFunc(c.list, func(x Condition) bool { return x.Type == typ })
	if i < 0 {
		return Condition{}, false
	}
	return c.list[i], true
}

// List returns a copy of the conditions, in the order first set; never
// nil, so the answer has an array.
func (c *Conditions) List() []Condition {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Condition{}, c.list...)
}

// Ready reports whether Write answers 200.
func (c *Conditions) Ready() bool {
	c.mu.Lock()
	ready, list := c.ready, slices.Clone(c.list)
	c.mu.Unlock()
	if ready != nil {
		return ready(list)
	}
	return !slices.ContainsFunc(list, func(x Condition) bool { return x.Status == False && x.Severity != SeverityInfo })
}

// Answer is the health answer: 200 and status "ok" when ready, else 503
// with the message of the first False condition, or its type, as status,
// else of the first Unknown one with a message, such as a first fetch
// going on; "not ready" when a gating condition is not set yet.
type Answer struct {
	Status     string      `json:"status"`
	Conditions []Condition `json:"conditions"`
	Replica    Replica     `json:"replica"`
}

// Replica tells the replicas of a plugin apart, for core.
type Replica struct {
	// ID is new each time the process starts.
	ID string `json:"id"`
	// Name is the host's: a container's or pod's name.
	Name    string    `json:"name,omitempty"`
	Started time.Time `json:"started"`
	// OwnRecords is SetOwnRecords'.
	OwnRecords bool `json:"ownRecords,omitempty"`
}

// process is this one.
var process = sync.OnceValue(func() Replica {
	name, _ := os.Hostname()
	return Replica{ID: rand.Text(), Name: name, Started: time.Now().UTC()}
})

func (c *Conditions) replica() Replica {
	r := process()
	c.mu.Lock()
	defer c.mu.Unlock()
	r.OwnRecords = c.own
	return r
}

// Answer returns the HTTP status and body Write sends.
func (c *Conditions) Answer() (int, Answer) {
	list := c.List()
	if c.Ready() {
		return http.StatusOK, Answer{Status: "ok", Conditions: list, Replica: c.replica()}
	}
	text := ""
	for _, x := range list {
		if x.Status == False {
			text = x.Message
			if text == "" {
				text = x.Type + " is False"
			}
			break
		}
	}
	for _, x := range list {
		if text == "" && x.Status == Unknown && x.Message != "" {
			text = x.Message
		}
	}
	if text == "" {
		text = "not ready"
	}
	return http.StatusServiceUnavailable, Answer{Status: text, Conditions: list, Replica: c.replica()}
}

// Write answers the health check: 200 when ready, else 503, with the
// conditions.
func (c *Conditions) Write(w http.ResponseWriter) {
	code, a := c.Answer()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(a)
}

// ServeHTTP serves Write, so a plugin may route GET /_kigumi/health to
// its Conditions.
func (c *Conditions) ServeHTTP(w http.ResponseWriter, _ *http.Request) { c.Write(w) }
