# Scorecards

Set a standard for your services, bring it in without a surprise, and add facts of your own. The [scorecards plugin](../scorecards/README.md#quick-start) has to run.

## 1. Write a small one

Start with a few checks that most teams agree on. Two levels are enough:

```yaml
# scorecards.yaml, in a repository the catalog reads
apiVersion: scorecard.kigumi/v1
kind: Scorecard
metadata:
  name: production-ready
  namespace: kigumi-system       # one of globalNamespaces: for every team
  title: Production ready
  access:                        # everyone can see what is asked of them
    - {role: everyone, permissions: [catalog.entity.read]}
spec:
  owner: platform
  notify: false                  # tell nobody yet
  match: {kinds: [component], types: [service], lifecycles: [production]}
  scale:
    levels:
      - {id: basic, title: Basic, color: blue}
      - {id: ready, title: Ready, color: green}
  checks:
    - id: described
      title: Has a description
      level: basic
      expression: entity.metadata.?description.orValue("") != ""
      message: Add metadata.description, so others know what it is for.
    - id: documented
      title: Has docs
      level: ready
      expression: facts.docs.count > 0
      message: Write a runbook, and add a Documentation entity for it.
```

- **`message`** says what to do, not what is wrong. It is what a team reads on its service's page.
- **`docs.count`** is a fact the [docs plugin](../docs/README.md#in-a-scorecard) offers. [Where facts come from](../scorecards/README.md#where-facts-come-from) lists more.

## 2. Try it before you merge

```sh
kigumi catalog validate --server https://kigumi.example.com scorecards.yaml
```

It finds mistakes in the expressions. For a scorecard that is already there, it also tells how many entities would change level. Run it in the pull request's CI.

After the merge, see how a service does, and why:

```sh
kigumi scorecard explain checkout --scorecard production-ready
```

## 3. Bring it in

Look at the Scorecards page first. "Most common to fix" shows the checks most services fail. If nearly all fail one, ask whether the check is right before you ask teams to fix it.

Then tell people:

1. **Remove `notify: false`.** From now on, owners hear when a service [drops a level](../scorecards/README.md#notifications). They hear nothing about the level it has today.
2. **Set a goal** with a date. Owners who aren't there yet are told 14 and 3 days before:

    ```yaml
    goals:
      - {id: all-basic, title: Every service is Basic, level: basic, by: 2027-06-30}
    ```

3. **Show the level** beside each service's name, with `badge: true` and the catalog's [`entityPage.badges`](../catalog/docs/entity-pages.md#header-badges).

## 4. Make it stricter

Give a new check a date. Until then people see it as coming up, and it lowers no level:

```yaml
- id: on-call
  title: Someone is on call
  level: ready
  startsOn: 2027-09-01
  expression: facts.oncall.people >= 2
  message: Put at least two people in its on-call schedule.
```

A service that can't pass gets a [`ScorecardExemption`](../scorecards/README.md#exemptions), with a reason and an end. It lives beside the scorecard, so the scorecard's owners approve it in review.

## 5. Add facts of your own

The check above reads `facts.oncall.people`. Any plugin can offer such a fact. This makes one in Go:

```sh
kigumi plugins new oncall
```

Name the capability in its `plugin.yml`:

```yaml
provides: [fact-source.v1]
```

Then offer the fact, in a new file `facts.go`:

```go
package main

import (
	"context"
	"net/http"
	"time"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/facts"
)

// onCall is how many people are on call for a component, by its ref. Fill it
// from your tool in the background, not while you are asked.
type onCall interface {
	People(component string) (n int, seen time.Time, ok bool)
}

func offerFacts(mux *http.ServeMux, tool onCall) {
	source := &facts.Source{
		Facts: func() []facts.Fact {
			return []facts.Fact{{
				Name: "oncall.people", Title: "People on call",
				Description: "How many people are in its on-call schedule.",
				Type:        facts.Number, Kinds: []string{"component"}, MaxAge: 24 * time.Hour,
			}}
		},
		Read: func(_ context.Context, q facts.Query) (*facts.Answer, error) {
			out := &facts.Answer{}
			for _, ref := range q.Entities {
				if n, seen, ok := tool.People(ref); ok { // left out: unknown
					out.Items = append(out.Items, facts.EntityFacts{Entity: ref, Facts: []facts.Value{
						{Name: "oncall.people", Value: n, ObservedAt: seen},
					}})
				}
			}
			return out, nil
		},
	}
	source.Routes(mux)
}
```

Call `offerFacts` in `handler`, where the starter adds its other routes. Add the plugin to `kigumi.yml`, and the check can read the fact.

- **Name it after what it is about,** not after your tool. Then you can change tools and keep the scorecard.
- **Leave out what you don't know.** The check is then unknown, which isn't the same as failed.
- **Tell of changes** with an event, so levels follow in seconds instead of within an hour.

[Facts about entities](../../kigumi/docs/plugins/providing.md#facts-about-entities) has the rules for any language, and [the SDK's `facts`](../sdk/docs/providing.md#facts) the rest for Go.

## Back it up

The scorecards are files in git. The plugin's database has what git doesn't: the history of each entity's levels, for 400 days. `kigumi db export` [backs it up](backup.md) with the other plugins' records.

Without a backup you lose the history, not the levels. Those are worked out again.
