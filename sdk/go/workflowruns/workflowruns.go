// Package workflowruns holds what every workflow.v1 engine does the same way
// when it shows and acts on runs: the statuses and actions of the contract,
// the permission each action needs, the context a permission check on a run
// gets, and the pages a log is cut into. Engines share it so no two of them
// answer the same run differently; a test ties the constants and limits to
// workflow.v1's openapi.yml.
package workflowruns

import (
	"slices"
	"strings"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/permissions"
)

// Status is where a run is, as workflow.v1's RunStatus says.
type Status = string

const (
	StatusQueued    Status = "queued"
	StatusWaiting   Status = "waiting"
	StatusRunning   Status = "running"
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
)

// Statuses are all of a run's statuses, in the contract's order.
var Statuses = []Status{StatusQueued, StatusWaiting, StatusRunning, StatusSucceeded, StatusFailed, StatusCancelled}

// StepStatus is where a step is, as workflow.v1's StepStatus says: a run's
// statuses and two only a step has.
type StepStatus = string

const (
	StepSkipped    StepStatus = "skipped"
	StepNotStarted StepStatus = "not_started"
)

// StepStatuses are all of a step's statuses, in the contract's order.
var StepStatuses = append(slices.Clone(Statuses), StepSkipped, StepNotStarted)

// Action is something a user may do to a run, as workflow.v1's RunAction says.
type Action = string

const (
	ActionStop   Action = "stop"
	ActionCancel Action = "cancel" // a queued run, which has not started
	ActionRetry  Action = "retry"
	ActionRerun  Action = "rerun"
	ActionDelete Action = "delete"
)

// Actions are all the actions, in the contract's order.
var Actions = []Action{ActionStop, ActionCancel, ActionRetry, ActionRerun, ActionDelete}

// The permissions on the entity a run is seen through, workflow.v1's.
const (
	PermRunRead   = permissions.WorkflowRunRead
	PermLogRead   = permissions.WorkflowLogRead
	PermRunStart  = permissions.WorkflowRunStart
	PermRunStop   = permissions.WorkflowRunStop
	PermRunDelete = permissions.WorkflowRunDelete
)

// RunChanged is workflow.v1's own event type, which every engine publishes
// (manifest events.provides) each time a run changes, and a plugin
// subscribes to once to hear every engine. Its data is RunChangedData.
const RunChanged = "workflow.run.changed.v1"

// RunChangedData is RunChanged's data: the run, never its params or logs.
type RunChangedData struct {
	Run       string   `json:"run"`                 // the engine's id
	Workflows []string `json:"workflows,omitempty"` // full refs, at most 20
	Entity    string   `json:"entity,omitempty"`
	StartedBy string   `json:"startedBy,omitempty"` // a full ref
}

// Permission is the permission an action needs, and false for a name that is
// no action, so an engine refuses one it does not know before it asks
// anyone.
func Permission(action Action) (string, bool) {
	switch action {
	case ActionStop, ActionCancel:
		return PermRunStop, true
	case ActionRetry, ActionRerun:
		return PermRunStart, true
	case ActionDelete:
		return PermRunDelete, true
	}
	return "", false
}

// Entities is every entity a run touches, once each by ref, in the order
// added: the one it is started for, then its entity fields'. They go in
// the permission check's context.entities by ref; the permission provider
// reads them in full.
type Entities struct {
	refs []string
}

// Add adds an entity unless one with the same ref is there. Refs are
// compared as given, so a caller gives them in one case.
func (e *Entities) Add(ref string) {
	if !slices.Contains(e.refs, ref) {
		e.refs = append(e.refs, ref)
	}
}

// Context is the context of a permission check on a run, so a policy can tell
// a production run from others: labels (key=value pairs) is always there as
// context.labels, a map; target, the ref of the entity the run is for, as
// context.target; ents as context.entities and fields, the run's entity
// fields (by name, authz.Entity or a list of them), as context.fields, each
// only when there is something. Entities go by ref (authz.Entity): the
// permission provider reads them in full. ents may be nil.
func Context(labels []string, target string, ents *Entities, fields map[string]any) map[string]any {
	byKey := make(map[string]string, len(labels))
	for _, l := range labels {
		k, v, _ := strings.Cut(l, "=")
		byKey[k] = v
	}
	cx := map[string]any{"labels": byKey}
	if target != "" {
		cx["target"] = authz.Entity(target)
	}
	if ents != nil && len(ents.refs) > 0 {
		refs := make([]any, len(ents.refs))
		for i, ref := range ents.refs {
			refs[i] = authz.Entity(ref)
		}
		cx["entities"] = refs
	}
	if len(fields) > 0 {
		cx["fields"] = fields
	}
	return cx
}

const (
	// MaxLogLines is how many lines a LogPage holds at most.
	MaxLogLines = 1000
	// MaxLineBytes is where a log line is cut.
	MaxLineBytes = 16 << 10
)

// LogPage is workflow.v1's LogPage: the lines of a log from line From, of
// Total.
type LogPage struct {
	From  int      `json:"from"` // 0-based number of Lines[0]
	Lines []string `json:"lines"`
	Total int      `json:"total"`
}

// Lines splits a log into its lines, whether they end in \n or \r\n; the
// empty piece after a final newline is not a line.
func Lines(content string) []string {
	if content == "" {
		return []string{}
	}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// Page is the page of lines an engine answers: up to MaxLogLines from line
// offset (0-based), or the last of them when offset is nil. An offset past
// the end gives no lines, with From the total; a negative one is 0. Each
// line is cut at MaxLineBytes, on a character boundary.
func Page(lines []string, offset *int) LogPage {
	total := len(lines)
	from := max(0, total-MaxLogLines)
	if offset != nil {
		from = min(max(0, *offset), total)
	}
	part := lines[from:min(total, from+MaxLogLines)]
	page := LogPage{From: from, Lines: make([]string, len(part)), Total: total}
	for i, l := range part {
		page.Lines[i] = cut(l)
	}
	return page
}

func cut(s string) string {
	if len(s) <= MaxLineBytes {
		return s
	}
	n := MaxLineBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
