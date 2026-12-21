package main

import (
	"encoding/json"
	"strings"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// A Workflow's repository triggers (spec.triggers) are kigumi's: the
// workflows plugin starts their runs as the trigger's serviceAccount,
// naming the trigger. The engine takes a trigger only from that account
// and only one the Workflow has, so nobody passes a run off as a
// trigger's (workflow.v1 startRun, bad_trigger).

// triggerLabel names the Workflow trigger that started a run; such a run's
// trigger is repository.
const triggerLabel = "kigumi-trigger"

// paramTrigger is the run param that holds what the run is told of the
// change that started it, as one JSON object, {} for a run no trigger
// started.
const paramTrigger = "KIGUMI_TRIGGER"

// startTrigger is a startRun's trigger part.
type startTrigger struct {
	Trigger     string         `json:"trigger"`
	Cause       string         `json:"cause"`
	TriggerData map[string]any `json:"triggerData"`
}

// triggerProblem says why the caller may not start a run of e as trigger
// name, "" when it may: the Workflow has the trigger, and the caller is its
// service account.
func triggerProblem(e *entity, name, caller string) string {
	ts, _ := catalogspec.ParseTriggers(e.Spec)
	for _, t := range ts {
		if t.Name != name {
			continue
		}
		if caller == "" || caller != accountRef(t.ServiceAccount) {
			return "only the trigger's service account starts its runs"
		}
		return ""
	}
	return "the Workflow has no trigger " + name
}

// accountRef is the full ref of a trigger's serviceAccount: a name, or
// serviceaccount:<namespace>/<name>, service accounts being in default.
func accountRef(s string) string {
	s = strings.ToLower(strings.TrimPrefix(s, "serviceaccount:"))
	if !strings.Contains(s, "/") {
		s = "default/" + s
	}
	return "serviceaccount:" + s
}

// triggerParam is KIGUMI_TRIGGER's value for a run started with data.
func triggerParam(data map[string]any) string {
	if data == nil {
		return "{}"
	}
	b, err := json.Marshal(data)
	if err != nil {
		return "{}"
	}
	return string(b)
}
