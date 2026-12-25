package main

import (
	"encoding/json"
	"slices"
	"strings"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// A Workflow's repository triggers (spec.triggers) start runs when the scm
// plugin hears of a change to a repository: this file says whether a change
// matches a trigger, evaluate.go what then starts.

// The scm.v1 events a trigger listens to, by the kind of change.
const (
	eventPush        = "scm.push.v1"
	eventPullRequest = "scm.pullrequest.v1"
	eventTag         = "scm.tag.v1"
)

// eventImage is registry.v1's push of an image.
const eventImage = "registry.push.v1"

// scmEvents are the scm plugin's events the plugin subscribes to;
// registryEvents the registry plugin's.
var (
	scmEvents      = []string{eventPush, eventPullRequest, eventTag}
	registryEvents = []string{eventImage}
)

// The reasons of a trigger's decision about a change: Started, or why not.
// They are the decision log's and the trigger_decisions_total metric's.
const (
	reasonStarted           = "Started"           // a run started, or one with its id had
	reasonNotListening      = "NotListening"      // the trigger takes no change of this kind
	reasonDeleted           = "Deleted"           // the branch or tag was deleted
	reasonBranch            = "Branch"            // a branch its branches leave out
	reasonTag               = "Tag"               // a tag its tags leave out
	reasonAction            = "Action"            // a pull request action its actions leave out
	reasonLabels            = "Labels"            // a pull request whose labels its labels leave out
	reasonDraft             = "Draft"             // a draft pull request, which drafts: skip leaves out
	reasonFork              = "Fork"              // a pull request from a fork, which forks: ignore leaves out
	reasonForkApproval      = "ForkNeedsApproval" // a pull request from a fork, which waits for approval
	reasonApprovalRefused   = "ApprovalRefused"   // someone refused a fork's pull request
	reasonQueued            = "Queued"            // waits for a run of the same key to end
	reasonSuperseded        = "Superseded"        // a newer change came while it waited
	reasonWithdrawn         = "Withdrawn"         // the pull request closed, or it was no fork's, while it waited
	reasonSkipMarker        = "SkipMarker"        // the newest commit's message holds a skip marker
	reasonCondition         = "Condition"         // its when is false
	reasonConditionFailed   = "ConditionFailed"   // its when couldn't be worked out
	reasonDebounced         = "Debounced"         // waits its debounce for newer changes
	reasonRateLimited       = "RateLimited"       // more runs in a minute than its rateLimit
	reasonRunStatus         = "RunStatus"         // the run it follows ended as its statuses leave out
	reasonPaused            = "Paused"            // the engine has the workflow paused
	reasonPaths             = "Paths"             // none of the files changed match its paths
	reasonUnknownPaths      = "UnknownPaths"      // the files changed are not known, and onUnknownPaths is skip
	reasonEntities          = "Entities"          // a delivery event about an entity the trigger doesn't select
	reasonEntityNotReadable = "EntityNotReadable" // a delivery event about an entity the account can't read
	reasonEventNotReadable  = "EventNotReadable"  // a delivery event the account may not see
	reasonNoEntities        = "NoEntities"        // matchedEntities, but no entity it targets holds a changed file
	reasonFanOut            = "FanOut"            // more entities than fanOut.max
	reasonSuspended         = "Suspended"         // the Workflow's spec.suspend holds
	reasonAccount           = "AccountNotAllowed" // the service account cannot be assumed, or is not the Workflow owner's
	reasonRepository        = "RepositoryNotReadable"
	reasonDenied            = "Denied"      // the engine refused the run, such as for workflow.run.start
	reasonStartFailed       = "StartFailed" // the engine, core or the catalog could not be reached in time
	reasonWorkflowNotReady  = "WorkflowNotReady"
)

// reasonText says a reason to people, for a decision with no message of
// its own.
var reasonText = map[string]string{
	reasonStarted:           "Started",
	reasonNotListening:      "The trigger takes no change of this kind",
	reasonDeleted:           "The branch or tag was deleted",
	reasonBranch:            "The trigger's branches leave this branch out",
	reasonTag:               "The trigger's tags leave this tag out",
	reasonAction:            "The trigger's actions leave this pull request action out",
	reasonLabels:            "The pull request's labels don't match the trigger's",
	reasonDraft:             "Draft pull requests don't start runs",
	reasonFork:              "Pull requests from forks don't start runs",
	reasonForkApproval:      "Waits for someone to approve a pull request from a fork",
	reasonApprovalRefused:   "Someone refused its runs",
	reasonSkipMarker:        "The commit message asks to skip runs",
	reasonPaths:             "None of the changed files match the trigger's paths",
	reasonUnknownPaths:      "The changed files aren't known, and the trigger skips such changes",
	reasonCondition:         "The trigger's condition is false",
	reasonConditionFailed:   "The trigger's condition couldn't be worked out",
	reasonRunStatus:         "The run ended in a status the trigger doesn't take",
	reasonEntities:          "The trigger doesn't select the entity",
	reasonEntityNotReadable: "The trigger's service account can't read the entity",
	reasonEventNotReadable:  "The trigger's service account can't see the event",
	reasonNoEntities:        "No target holds a changed file",
	reasonFanOut:            "More entities than the trigger's fanOut allows",
	reasonPaused:            "The workflow is paused in its engine",
	reasonSuspended:         "The Workflow is suspended",
	reasonDebounced:         "Waits for newer changes",
	reasonQueued:            "Waits for a run of the same ref to end",
	reasonSuperseded:        "A newer change came while it waited",
	reasonWithdrawn:         "It was withdrawn while it waited",
	reasonRateLimited:       "More runs in a minute than the trigger's rate limit",
	reasonAccount:           "The trigger's service account can't be used",
	reasonRepository:        "The repository can't be read",
	reasonDenied:            "The engine refused the run",
	reasonStartFailed:       "The run couldn't be started",
	reasonWorkflowNotReady:  "The Workflow isn't ready",
}

// reasons is every reason, in the order docs/triggers.md lists them.
var reasons = []string{reasonStarted, reasonNotListening, reasonDeleted, reasonBranch, reasonTag, reasonAction, reasonLabels, reasonDraft,
	reasonFork, reasonForkApproval, reasonApprovalRefused, reasonSkipMarker, reasonPaths, reasonUnknownPaths,
	reasonCondition, reasonConditionFailed, reasonRunStatus, reasonEntities, reasonEntityNotReadable, reasonEventNotReadable, reasonNoEntities, reasonFanOut, reasonPaused,
	reasonSuspended, reasonDebounced, reasonQueued, reasonSuperseded, reasonWithdrawn, reasonRateLimited, reasonAccount, reasonRepository, reasonDenied, reasonStartFailed, reasonWorkflowNotReady}

// problemReasons are the decisions that are the Workflow's team's to fix,
// or to act on: its TriggersReady condition says the last.
var problemReasons = []string{reasonFanOut, reasonConditionFailed, reasonRateLimited, reasonEventNotReadable, reasonAccount, reasonRepository, reasonDenied, reasonStartFailed, reasonWorkflowNotReady}

// change is an scm.v1 event's data.
type change struct {
	Host          string                 `json:"host"`
	URL           string                 `json:"url"`
	Repositories  []string               `json:"repositories"`
	Ref           string                 `json:"ref"`
	Before        string                 `json:"before"`
	After         string                 `json:"after"`
	Created       bool                   `json:"created"`
	Deleted       bool                   `json:"deleted"`
	Forced        bool                   `json:"forced"`
	Actor         struct{ Login string } `json:"actor"`
	DeliveryID    string                 `json:"deliveryId"`
	Files         []changedFile          `json:"files"`
	FilesComplete bool                   `json:"filesComplete"`
	FilesTotal    int                    `json:"filesTotal"`
	Skip          struct {
		Markers []string `json:"markers"`
	} `json:"skip"`
	// Image is a registry push's, made from its event (readChange).
	Image       *imageChange `json:"-"`
	PullRequest *struct {
		Number int      `json:"number"`
		Action string   `json:"action"`
		Source string   `json:"source"`
		Fork   bool     `json:"fork"`
		Draft  bool     `json:"draft"`
		Title  string   `json:"title"`
		Href   string   `json:"href"`
		Labels []string `json:"labels"`
	} `json:"pullRequest"`
}

// imageChange is what a registry.v1 push tells of an image.
type imageChange struct {
	Registry  string
	Tag       string
	Digest    string
	MediaType string
}

// readChange reads an event's data as a change: a registry push as a
// change whose ref is the tag.
func readChange(ev scmEvent) (change, error) {
	var c change
	if ev.Type != eventImage {
		err := json.Unmarshal(ev.Data, &c)
		return c, err
	}
	var p struct {
		Registry     string                 `json:"registry"`
		URL          string                 `json:"url"`
		Repositories []string               `json:"repositories"`
		Tag          string                 `json:"tag"`
		Digest       string                 `json:"digest"`
		MediaType    string                 `json:"mediaType"`
		Actor        struct{ Login string } `json:"actor"`
		DeliveryID   string                 `json:"deliveryId"`
	}
	if err := json.Unmarshal(ev.Data, &p); err != nil {
		return c, err
	}
	c.Host, c.URL, c.Repositories, c.Ref, c.Actor, c.DeliveryID = p.Registry, p.URL, p.Repositories, p.Tag, p.Actor, p.DeliveryID
	c.Image = &imageChange{Registry: p.Registry, Tag: p.Tag, Digest: p.Digest, MediaType: p.MediaType}
	return c, nil
}

type changedFile struct {
	Path    string `json:"path"`
	OldPath string `json:"oldPath"`
	Change  string `json:"change"`
}

// shortRef is a branch or tag's short name: main of refs/heads/main.
func shortRef(ref string) string {
	for _, p := range []string{"refs/heads/", "refs/tags/"} {
		if s, ok := strings.CutPrefix(ref, p); ok {
			return s
		}
	}
	return ref
}

// eventKind is what the trigger's repository calls an event's kind.
func eventKind(typ string) string {
	switch typ {
	case eventPush:
		return "push"
	case eventPullRequest:
		return "pullRequest"
	case eventTag:
		return "tag"
	case eventImage:
		return "image"
	}
	return ""
}

// match says whether the change, of event type typ, is t's: reasonStarted
// when it is, with the files that matched its paths (renamed files by
// either name) and whether the files changed are known in full.
func match(t *catalogspec.Trigger, typ string, c *change) (reason string, files []string, known bool) {
	r := t.Repository
	if c.Deleted {
		return reasonDeleted, nil, false
	}
	var paths catalogspec.Globs
	switch eventKind(typ) {
	case "push":
		if r.Push == nil {
			return reasonNotListening, nil, false
		}
		if !r.Push.Branches.Match(shortRef(c.Ref)) {
			return reasonBranch, nil, false
		}
		paths = r.Push.Paths
	case "pullRequest":
		pr := r.PullRequest
		if pr == nil || c.PullRequest == nil {
			return reasonNotListening, nil, false
		}
		if !pr.Branches.Match(shortRef(c.Ref)) {
			return reasonBranch, nil, false
		}
		if !slices.Contains(r.PullRequestActions(), c.PullRequest.Action) {
			return reasonAction, nil, false
		}
		if !labelsMatch(pr.Labels, c.PullRequest.Labels) {
			return reasonLabels, nil, false
		}
		if c.PullRequest.Draft && pr.Drafts != "run" {
			return reasonDraft, nil, false
		}
		if c.PullRequest.Fork {
			if pr.Forks == "approve" {
				return reasonForkApproval, nil, false
			}
			return reasonFork, nil, false
		}
		paths = pr.Paths
	case "tag":
		if r.Tag == nil {
			return reasonNotListening, nil, false
		}
		if !r.Tag.Tags.Match(shortRef(c.Ref)) {
			return reasonTag, nil, false
		}
		return reasonStarted, nil, false
	case "image":
		if r.Image == nil || c.Image == nil {
			return reasonNotListening, nil, false
		}
		if !r.Image.Tags.Match(c.Image.Tag) {
			return reasonTag, nil, false
		}
		return reasonStarted, nil, false
	default:
		return reasonNotListening, nil, false
	}
	markers := r.Markers()
	if slices.ContainsFunc(c.Skip.Markers, func(m string) bool { return slices.Contains(markers, m) }) {
		return reasonSkipMarker, nil, false
	}
	if !c.FilesComplete {
		if r.OnUnknownPaths == "skip" {
			return reasonUnknownPaths, nil, false
		}
		return reasonStarted, nil, false
	}
	for _, f := range c.Files {
		switch {
		case paths.Match(f.Path):
			files = append(files, f.Path)
		case f.OldPath != "" && paths.Match(f.OldPath):
			files = append(files, f.OldPath)
		}
	}
	// Without paths, any change is the trigger's, even one of no files,
	// such as a branch made where another is.
	if len(files) == 0 && (len(paths.Include) > 0 || len(paths.Exclude) > 0) {
		return reasonPaths, nil, true
	}
	return reasonStarted, files, true
}

// labelsMatch says whether a pull request's labels pass the trigger's:
// one matches an include, when there are any, and none an exclude.
func labelsMatch(g catalogspec.Globs, labels []string) bool {
	if len(g.Include) > 0 {
		inc := catalogspec.Globs{Include: g.Include}
		if !slices.ContainsFunc(labels, inc.Match) {
			return false
		}
	}
	if len(g.Exclude) > 0 {
		exc := catalogspec.Globs{Include: g.Exclude}
		if slices.ContainsFunc(labels, exc.Match) {
			return false
		}
	}
	return true
}
