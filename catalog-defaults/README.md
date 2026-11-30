# catalog-defaults

Fills in catalog entity fields their authors left out, by rules the
platform and teams write as code: an `env` label taken from the namespace
(`payments-prod` gives `prod`), a default lifecycle, a runbook link made
from the name. A rule is a `DefaultRule` entity, reviewed like any other
change. The plugin provides `entity-defaults.v1`, so every source, git,
files or another plugin's, gets the same defaults without each writing
them.

## What it does and does not do

- **It only fills gaps.** The catalog fills a field in only where the
  entity has no value, and records which plugin and rule set it, so an
  entity's page says so. A value the entity has always stays: a rule is a
  default, never an override.
- **The source keeps the entity as written.** Validation, relations,
  permission checks and queries see the filled-in entity; the file in git
  does not change.
- **It never fills in configuration.** Kinds of a group ending in
  `.kigumi`, such as `ValidationRule`, `Policy` and `DefaultRule` itself,
  stay exactly as written: the catalog does not send them, and the plugin
  leaves them alone if it does.
- **Rules are the catalog's.** The catalog sends every DefaultRule with
  each request, so a merged rule takes effect in the same load, and the
  answer depends on nothing else. Which namespaces' rules apply
  everywhere is the catalog's `globalNamespaces`, sent with each request
  too, so there is one list; the plugin takes no configuration.

## Quick start

```yaml
plugins:
  - name: catalog
    config:
      extraKindSchemas: [../catalog-defaults/schemas]   # DefaultRule
      globalNamespaces: [kigumi-system]   # only the platform's owners write here
  - name: catalog-defaults
    run: ./catalog-defaults/bin/catalog-defaults
```

```yaml
apiVersion: defaults.kigumi/v1
kind: DefaultRule
metadata:
  name: env-from-namespace
  namespace: kigumi-system
  title: Environment label from the namespace
spec:
  owner: admins
  match: {kinds: [component, resource]}
  when: entity.metadata.namespace.contains("-")
  set:
    metadata:
      labels:
        env: '{namespace|afterlast:-}'
    spec:
      lifecycle: production
```

A component `receipts` in `payments-prod` without an `env` label gets
`env: prod`, and `lifecycle: production` unless it says otherwise; one in
`default` gets neither, since its namespace has no `-`.

## DefaultRule

| Field | Description |
|---|---|
| `spec.owner` | Who answers for the rule, a group or a user (`user:<name>`). Required. |
| `spec.match` | The entities it fills in: an entity selector (kigumi's docs/catalog-entities.md, "Entity selectors"), including `not` to leave entities out. Not a `filter` (the CEL of a rule is its `when`), nor `me` and `my-groups` (a rule is applied for no user), `tiers`, `problems`, `owners`, `systems`, `environments`, `within` or `relations` (defaults are filled in before the catalog knows an entity's tier, problems or what it is inside, and entity-defaults.v1 sends entities without relations, which a default may add; match a ref field with `fields`, such as `fields: {spec.owner: "group:default/payments"}`), nor a key a selector does not have, which would fill in more than meant: such a rule is not applied, with a problem saying so. Required. |
| `spec.match.kinds` | Kinds, as lowercase kind refs: `component`, `resource`, or another group's with its group; one without its group would fill in nothing, so the rule is not applied. Configuration kinds, of a group ending in `.kigumi`, are never filled in: a rule that names them gets a warning. 1 to 20. Required. |
| `spec.when` | A CEL expression, true when the rule fills the entity in. Up to 2000 characters. Not `tier` or `within`: defaults are filled in before the catalog knows an entity's Environment or what it is inside, and may set them; read the ref fields instead, such as `entity.spec.system`. |
| `spec.set` | The fields to fill in, as a map in the shape of the entity: a map recurses, a string is a [template](#templates), any other value, a number, a bool or a list, is filled in as written. Up to 100 fields. Required. |
| `spec.set.metadata` | `labels` and `annotations`, each a map of strings, `title` and `description`, strings, `tags`, a list of strings, `links`, a list, and `access`, a map. Never the entity's name or namespace. |
| `spec.set.spec` | Any field of the entity's spec, at any depth: `lifecycle`, `system`, `profile.email`. |

A field `set` names outside these, such as `kind`, `apiVersion`,
`metadata.name` or `metadata.namespace`, is an error on the rule, and is
not filled in; the rule's other fields are. So is a label or annotation
that is not a string, and `null`.

A rule that cannot be applied, such as one whose template does not parse
or whose `when` does not compile, has a problem saying why, and fills in
nothing until it is fixed.

## Templates

A string in `set` is a field template, the same as a Workflow's `prefill`
and workflow-dagu's labels: text with fields of the entity in braces,
each with optional pipes, such as `{namespace|afterlast:-}` or
`https://runbooks.example.com/{name}`. The fields are `name`, `namespace`,
`kind`, `spec.<path>`, `labels.<key>` and `annotations.<key>`; the pipes
and what each gives are in [Templates](../guides/expressions.md#templates).
Write no spaces around `|`: `{namespace | afterlast:-}` does not parse.

A template reads the entity as its source has it, not as other rules fill
it in. One that names a field the entity does not have, or has empty or
not as a string, fills in nothing for that entity, which is not an error:
`{labels.team}` sets nothing on an entity without a `team` label. A string
has no way to write a brace as text, so a value with `{` or `}` is a
template, and one that does not parse is an error on the rule.

```yaml
apiVersion: defaults.kigumi/v1
kind: DefaultRule
metadata:
  name: runbooks
  namespace: kigumi-system
spec:
  owner: admins
  match: {kinds: [component], types: [service]}
  set:
    metadata:
      title: '{name|titlecase}'
      annotations:
        kigumi/runbook: 'https://runbooks.example.com/{spec.system|name}/{name}'
      tags: [service]
    spec:
      tier: 2
```

A service `payments-api` of the system `payments` gets the title
`Payments Api`, the runbook `https://runbooks.example.com/payments/payments-api`,
the tag `service` and `tier: 2` (each where it has none); one in no system
gets no runbook, the rest still.

## Conditions

`when` has one variable, `entity`: the entity as its source has it, refs
full, without relations. It has the functions every kigumi expression has,
from [`sdk/go/celx`](../sdk/README.md#celx), listed in
[Functions](../guides/expressions.md#functions), except `tier`: defaults
are filled in before the catalog knows an entity's Environment, and its
Environment may itself come from a default. Read
`entity.spec.?environment` instead. A `when` that calls it is not applied.

Optional types are on. Reading a field that is not there is an error, not
`null`: write `has(entity.spec.system)` or
`entity.spec.?lifecycle.orValue("")`. When `when` errors, or gives no bool,
on an entity, the rule leaves that entity alone, and says so in a warning
that names how, such as `a field it reads is missing`, but neither the
entity nor how many: the catalog sends a load in batches, and a warning
every batch words alike shows once. Evaluation is limited to a cost of
10000.

```cel
// Only what lives in a <team>-<env> namespace.
entity.metadata.namespace.contains("-")

// Only what names no system yet.
!has(entity.spec.system)

// Only services of the payments team.
entity.spec.?owner.orValue("") == "group:default/payments"
```

## Scope and who may set what

A rule fills in the entities in its own namespace. A rule in one of the
catalog's `globalNamespaces` fills in every namespace: put the platform's rules
there, and let only the platform's owners write it, as permission-rbac's
policies. So a team can give its own entities defaults, but never another
team's. A team's rule that names other namespaces in `match.namespaces`
gets a warning, since it never fills them in.

`spec.owner` and `metadata.access` decide who may see an entity, so only
a rule in a global namespace may set them: a team's rule that does gets an
error, and those fields are not filled in, its others are. The catalog
refuses them from any rule outside its global namespaces as well, and with
them every field that makes an ownership, membership, system or
environment relation, as the kind's schema says (a group's `spec.members`,
`spec.parent` and `spec.children`, a user's `spec.memberOf`, a
component's `spec.system` and `spec.environment`): those give access
across authors too, or decide which tier a change freeze checks. Labels
are not guarded: a team's rule fills only its own namespace, where the
team could write them anyway.

## Which rule wins

When several rules would fill in the same field of an entity, or one a
field within the other's (`spec.links` and `spec.links.docs`), one wins:

1. rules in the entity's own namespace, then the global ones, so a team
   refines the platform's defaults for its own entities;
2. within each, by the rule's ref, `defaultrule.defaults.kigumi:<namespace>/<name>`,
   in order.

Only the winner's value is answered. Each rule that loses gets one warning
per field and winner, naming neither the entities nor how many, since the
catalog sends a load in batches, such as
`spec.lifecycle comes from rule defaultrule.defaults.kigumi:team-a/lifecycle instead, on the entities both fill in`.
Leave the field out of one of them, or narrow its match. A field the
entity has itself is not a loss: the catalog keeps it, whichever rule
would fill it in.

## When rules apply

The catalog asks the plugin whenever it loads, with every DefaultRule as
`inputs`, and keeps the answer while the entity and the rules do not
change, so a merged rule shows on the entities it fills in with the next
load. Checking a change (`kigumi catalog validate --server`) asks it the
same way, for the proposed entities. When the change holds a rule, the
catalog's other entities are asked about too, and the check notes what
each rule would change of them before it merges:

```
rules.yaml:9: note: defaultrule.defaults.kigumi:kigumi-system/team-label (catalog-defaults) would fill 12 fields and stop filling 3 on 8 entities in the catalog, such as component:default/a, component:default/b, component:default/c and 5 more
```

A note never fails the check; it shows a reviewer how far the rule
reaches, counting only entities the token may read.

## Configuration

None. The rules are catalog entities, and the namespaces whose rules apply
everywhere are the catalog's `globalNamespaces`, which it sends with each
request. Any key under the plugin's `config` in kigumi.yml, such as a
`globalNamespaces` left from an older version, fails at start.

## Metrics

The plugin serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="catalog-defaults"`, and [the SDK's metrics](../sdk/README.md#the-sdks-metrics) too.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `catalog_defaults_requests_total` | counter | `mode` (`load`, `check`) | entity-defaults.v1 requests: `load` as the catalog loads, `check` for a change the catalog is asked to check |
| `catalog_defaults_request_duration_seconds` | histogram | `mode` | How long a request takes, its templates and whens included |
| `catalog_defaults_entities_total` | counter | `mode` | Entities sent to be filled in |
| `catalog_defaults_fields_filled_total` | counter | `mode` | Fields the rules filled in |
| `catalog_defaults_when_errors_total` | counter | `mode` | Rules whose `when` could not be told, each once a request and way it failed; such a rule fills nothing in there |
| `catalog_defaults_problems_total` | counter | `mode` | Problems answered, such as a rule not applied or a field another rule fills first |

## Development

```sh
make build   # bin/catalog-defaults and bin/plugin.yml
make test
```
