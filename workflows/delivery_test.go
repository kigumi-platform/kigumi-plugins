package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

// send adds a delivery event about an entity to the log.
func (tw *trigWorld) send(typ, entity, fields string) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	tw.sent = append(tw.sent, fmt.Sprintf(`{"id": "cd-%d", "type": "cdevents.%s.v1", "time": %q, "subject": %q, "data": {"cdevent": {"id": "x"}, "subject": {"content": {"n": 1}}%s}}`,
		len(tw.sent)+1, typ, time.Now().UTC().Format(time.RFC3339), entity, fields))
}

// newDeliveryWorld is a trigWorld that has read its event logs once, with
// the accounts allowed everything.
func newDeliveryWorld(t *testing.T, triggers string) *trigWorld {
	tw := newTrigWorld(t, triggers)
	tw.sent, tw.mayApprove = []string{}, true
	tw.ev.catchUp(context.Background())
	return tw
}

const verifyDeploy = `{"name": "verify", "serviceAccount": "ci", "event": {"types": ["service.deployed"], "entities": {"kinds": ["component"], "names": ["pay*"]}},
 "with": {"SERVICE": "{trigger.entity}", "BRANCH": "{name}-{trigger.environment}"}}`

const deployedTo = `, "outcome": "success", "environment": %q, "artifactId": "pkg:oci/pay@1"`

// An event about an entity the trigger selects starts one run as its
// account, told of the event; another type or entity starts nothing and is
// not kept.
func TestDeliveryStartsRun(t *testing.T) {
	tw := newDeliveryWorld(t, verifyDeploy)
	ctx := context.Background()
	tw.send("service.deployed", "component:default/pay", fmt.Sprintf(deployedTo, "prod"))
	tw.send("incident.detected", "component:default/pay", "")
	tw.send("service.deployed", "component:default/bill", "")
	tw.send("service.deployed", "resource:default/pay", "")
	tw.ev.catchUp(ctx)
	if len(tw.starts) != 1 || tw.startedAs[0] != "as-ci" {
		t.Fatalf("starts %v as %v", tw.starts, tw.startedAs)
	}
	b := tw.starts[0]
	values, _ := json.Marshal(b["values"])
	data, _ := b["triggerData"].(map[string]any)
	if string(values) != `{"BRANCH":"pay-prod","SERVICE":"component:default/pay"}` || b["cause"] != "cd-1" || b["entity"] != nil ||
		data["event"] != "service.deployed" || data["outcome"] != "success" || data["artifactId"] != "pkg:oci/pay@1" || data["data"] == nil {
		t.Errorf("%v values %s", b, values)
	}
	ds := tw.decisions()
	if len(ds) != 1 || ds[0].Reason != reasonStarted || ds[0].Type != "service.deployed" || ds[0].Subject != "component:default/pay" || ds[0].Environment != "prod" || ds[0].Outcome != "success" || ds[0].Entity != "" {
		t.Errorf("decisions %+v", ds)
	}
	// Read again, the run's id is the same.
	tw.ev.setCursor(tw.ev.deliveries, "0")
	tw.ev.catchUp(ctx)
	if len(tw.starts) != 2 || tw.starts[1]["id"] != b["id"] {
		t.Errorf("read again: %v", tw.starts)
	}
	if c, _ := tw.s.health.Get(condDeliveries); c.Status != "True" || c.Reason != "Reading" {
		t.Errorf("condition %+v", c)
	}
}

// Without a plugin that takes events in, the feed is off and says so.
func TestDeliveryNotInstalled(t *testing.T) {
	tw := newTrigWorld(t, verifyDeploy)
	tw.ev.catchUp(context.Background())
	if c, _ := tw.s.health.Get(condDeliveries); c.Status != "True" || c.Reason != "NotInstalled" {
		t.Errorf("condition %+v", c)
	}
}

// matchedEntities: the run is for the entity, when the targets select it.
func TestDeliveryMatchedEntities(t *testing.T) {
	tw := newDeliveryWorld(t, `{"name": "logs", "serviceAccount": "ci", "target": "matchedEntities", "event": {"types": ["incident.detected"]}}`)
	tw.send("incident.detected", "component:default/pay", "")
	tw.send("incident.detected", "system:default/shop", "")
	tw.ev.catchUp(context.Background())
	if len(tw.starts) != 1 || tw.starts[0]["entity"] != "component:default/pay" {
		t.Fatalf("starts %v", tw.starts)
	}
	if ds := tw.decisions(); len(ds) != 1 || ds[0].Entity != "component:default/pay" {
		t.Errorf("decisions %+v", ds)
	}
}

// An account that can't read the entity, or may not see its events,
// starts nothing, and the Workflow's readers learn nothing of the event.
func TestDeliveryNotTheAccounts(t *testing.T) {
	tw := newDeliveryWorld(t, verifyDeploy)
	tw.unreadable = []string{"component:default/pay"}
	tw.send("service.deployed", "component:default/pay", "")
	tw.ev.catchUp(context.Background())
	problem := func() string {
		tw.ev.mu.Lock()
		defer tw.ev.mu.Unlock()
		return tw.ev.problems["workflow:default/build"]["verify"]
	}
	if len(tw.starts) != 0 || len(tw.decisions()) != 0 || problem() != "" {
		t.Errorf("unreadable: %v %+v %q", tw.starts, tw.decisions(), problem())
	}
	tw.denied = []string{"cdevents.event.read"}
	tw.send("service.deployed", "component:default/payroll", "")
	tw.ev.catchUp(context.Background())
	if p := problem(); len(tw.starts) != 0 || len(tw.decisions()) != 0 || !strings.Contains(p, "cdevents.event.read") || strings.Contains(p, "payroll") {
		t.Errorf("not allowed: %v %+v %q", tw.starts, tw.decisions(), p)
	}
}

// What is wrong with the account is kept once, not for every event.
func TestDeliveryAccountProblemOnce(t *testing.T) {
	tw := newDeliveryWorld(t, verifyDeploy)
	tw.notAssumable = []string{"serviceaccount:default/ci"}
	tw.send("service.deployed", "component:default/pay", "")
	tw.send("service.deployed", "component:default/pay", "")
	tw.ev.catchUp(context.Background())
	if ds := tw.decisions(); len(ds) != 1 || ds[0].Reason != reasonAccount {
		t.Errorf("decisions %+v", ds)
	}
}

// when sees the event, its data in full and the entity.
func TestDeliveryWhen(t *testing.T) {
	when := `trigger.environment == "prod" && trigger.url == "" && trigger.data.subject.content.n == 1 && entity.metadata.name == "pay"`
	tw := newDeliveryWorld(t, strings.Replace(verifyDeploy, `"event":`, `"when": `+string(must(json.Marshal(when)))+`, "event":`, 1))
	tw.send("service.deployed", "component:default/pay", fmt.Sprintf(deployedTo, "staging"))
	tw.send("service.deployed", "component:default/pay", fmt.Sprintf(deployedTo, "prod"))
	tw.ev.catchUp(context.Background())
	if got := tw.reasons(); len(tw.starts) != 1 || !slices.Equal(got, []string{"cd-1 Condition", "cd-2 Started"}) {
		t.Errorf("starts %v, decisions %v", tw.starts, got)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// Events wait only for their own kind: a deploy to staging is not held
// back by one to production, a second one to production is.
func TestDeliveryConcurrency(t *testing.T) {
	tw := newDeliveryWorld(t, verifyDeploy)
	for _, env := range []string{"prod", "staging", "prod"} {
		tw.send("service.deployed", "component:default/pay", fmt.Sprintf(deployedTo, env))
	}
	tw.ev.catchUp(context.Background())
	if got := tw.reasons(); len(tw.starts) != 2 || !slices.Equal(got, []string{"cd-1 Started", "cd-2 Started", "cd-3 Queued"}) {
		t.Errorf("%d starts, decisions %v", len(tw.starts), got)
	}
}

// A reader sees what an event was about only if they can read the entity
// and may see its events.
func TestActivityHidesDeliveries(t *testing.T) {
	tw := newDeliveryWorld(t, verifyDeploy)
	tw.unreadable = []string{"component:default/secret"}
	for _, e := range []string{"component:default/pay", "component:default/secret"} {
		tw.ev.log.add(decision{Workflow: "workflow:default/build", Trigger: "verify", Type: "service.deployed", Subject: e, Outcome: "success", Environment: "prod", Reason: reasonStarted, Result: resultStarted})
	}
	list := func() []map[string]any {
		var ans struct{ Items []map[string]any }
		json.Unmarshal(tw.call("GET", apiPath+"/default/build/triggers/activity", "").Body.Bytes(), &ans)
		return ans.Items
	}
	hidden := func(d map[string]any) bool {
		return d["subject"] == nil && d["outcome"] == nil && d["environment"] == nil && d["subjectHidden"] == true
	}
	if ds := list(); len(ds) != 2 || !hidden(ds[0]) || ds[1]["subject"] != "component:default/pay" || ds[1]["environment"] != "prod" {
		t.Errorf("items %v", ds)
	}
	tw.denied = []string{"cdevents.event.read"}
	if ds := list(); len(ds) != 2 || !hidden(ds[0]) || !hidden(ds[1]) {
		t.Errorf("without cdevents.event.read: %v", ds)
	}
}

// Every event type a trigger takes has words, here and on the tab.
func TestDeliveryText(t *testing.T) {
	js, _ := os.ReadFile("web/triggers.js")
	for _, typ := range catalogspec.TriggerEventTypes {
		if deliveryText[typ] == "" || !strings.Contains(string(js), `"`+typ+`": "`) {
			t.Errorf("%s has no words", typ)
		}
	}
	if len(deliveryText) != len(catalogspec.TriggerEventTypes) {
		t.Errorf("words for %d types, a trigger takes %d", len(deliveryText), len(catalogspec.TriggerEventTypes))
	}
}

// The check finds an event's selector that takes nothing.
func TestEventSelectorProblem(t *testing.T) {
	for raw, bad := range map[string]bool{`{"kinds": ["component"]}`: false, `{"kinds": ["component"], "owners": ["my-groups"]}`: true, `{"colour": "red"}`: true} {
		if got := eventSelectorProblem(json.RawMessage(raw)); (got != "") != bad {
			t.Errorf("%s: %q", raw, got)
		}
	}
}
