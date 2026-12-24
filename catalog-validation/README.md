# catalog-validation

Checks catalog entities against rules the platform and teams write as code:
a field a kind must have, a naming pattern, the tiers a namespace may use. A
rule is a `ValidationRule` entity with a [CEL](https://cel.dev) expression,
reviewed like any other change. The plugin provides `entity-validator.v1`,
so the catalog shows each broken rule as a problem on the entity, and
`kigumi catalog validate --server` fails the change before it merges.

## What it does and does not do

- **It never blocks.** An entity that breaks a rule still loads, with a
  problem. An `error` fails `kigumi catalog validate`, so a pipeline that
  runs it keeps the change from merging; a `warning` only shows.
- **It checks entities, not people.** Who may do what is
  [permission-rbac](../permission-rbac/README.md)'s: a policy decides when
  someone acts, a rule decides what a correct entity looks like before
  anyone acts on it. Policies trust what rules keep correct, such as a
  freeze that asks an entity's `tier()`, which is only as good as its
  `spec.environment`.
- **Rules are the catalog's.** The plugin's configuration only says which
  namespaces' rules apply everywhere.

## Quick start

```yaml
plugins:
  - name: catalog
    config:
      extraKindSchemas: [../catalog-validation/schemas]   # ValidationRule
  - name: catalog-validation
    run: ./catalog-validation/bin/catalog-validation
    requires: [catalog.v1]
    config:
      globalNamespaces: [kigumi-system]   # only the platform's owners write here
```

```yaml
apiVersion: validation.kigumi/v1
kind: ValidationRule
metadata:
  name: services-name-environment
  namespace: kigumi-system
  description: Policies ask a service's tier, which comes from its Environment.
spec:
  owner: admins
  match: {kinds: [component, resource], types: [service, database]}
  expression: has(entity.spec.environment)
  message: "No environment: set it to the Environment this runs in, such as kigumi-system/prod."
  field: spec.environment
```

## ValidationRule

| Field | Description |
|---|---|
| `spec.owner` | Who answers for the rule, a group or a user (`user:<name>`). Required. |
| `spec.match` | The entities it checks: an entity selector (kigumi's docs/catalog-entities.md, "Entity selectors"), including `not` to leave entities out. Not a `filter` (CEL: a rule checked on its own has no user's view of an entity, and the CEL of a rule is its `expression`), nor `me` and `my-groups` (a rule is checked for no user), `tiers` or `problems` (the validator knows neither; call `tier` in the expression), nor a key a selector does not have, which would check more than meant: such a rule is not applied, with a problem saying so. `within`, such as `within: [domain:commerce]`, takes what is inside an entity at any depth, as the catalog sends it with each entity; a catalog that does not send it fails such a rule on every entity it may check, and what a changed rule would newly fail is what the catalog says its match selects. Required. |
| `spec.match.kinds` | Kinds, as lowercase kind refs: `component`, `environment`, or another group's with its group, such as `outgoingwebhook.notify.kigumi`; one without its group, such as `webhook`, would check nothing, so the rule is not applied. 1 to 20. Required. |
| `spec.severity` | `error`, the default, fails `kigumi catalog validate`; `warning` only shows. |
| `spec.expression` | A CEL expression, true when the entity passes. Up to 2000 characters. Required. |
| `spec.message` | What is wrong and how to fix it, shown on each entity that fails. The catalog shows the field and a link to the rule with it, so the message names neither. Up to 300 characters. Required. |
| `spec.field` | The field the problem is about, as a dotted path such as `spec.environment`. |

A rule applies to the entities in its own namespace. A rule in one of
`globalNamespaces` applies to every namespace: put the platform's rules
there and let only the platform's owners write it, as permission-rbac's
policies. So a team can hold itself to a convention of its own, but never
another team. A team's rule that names other namespaces in
`match.namespaces` gets a warning, since it never checks them.

A rule that cannot be applied, such as one whose expression does not
compile, has a problem saying why, and checks nothing until it is fixed.

## Expressions

The expression has one variable, `entity`: the entity as catalog.v1 answers
it, refs full and relations included. It has the functions every kigumi expression has, the same as in
permission-rbac's policies, from [`sdk/go/celx`](../sdk/README.md#celx):
CEL's standard ones, such as `startsWith`, `endsWith`, `contains` and
`matches` (RE2), its strings extension, such as `lowerAscii`, `split` and
`replace`, and these two; all of them, with an example each, are in
[Functions](../guides/expressions.md#functions).

- `ref(s, defaultKind)` normalizes an entity ref as catalog.v1 does.
- `tier(e)` is the tier of an entity, `production`, `staging`, `testing`,
  `development` or `other`: an Environment's own, else that of the
  Environment its `spec.environment` names, else `""`. `tier(s)` is that of
  the Environment a ref names.
- `within(e, s)` says whether an entity is inside the entity `s` names at
  any depth, through `domain`, `system`, `subdomainOf`, `subsystemOf`,
  `subcomponentOf` and a group's `parent`; `within(r, s)` that of the
  entity a ref names, such as one it depends on, for boundary rules. Refs
  name their kind.

Optional types are on. Reading a field that is not there is an error, not
`null`: write `has(entity.spec.environment)` or
`entity.spec.?environment.orValue("")`. A rule that cannot tell, because
its expression errors or gives no bool, fails the entity with why, so a
gap is seen rather than passed. Evaluation is limited to a cost of 10000.

```cel
// Names in production end in -prod.
tier(entity) != "production" || entity.metadata.name.endsWith("-prod")

// This namespace deploys to staging and development only.
tier(entity) in ["", "staging", "development"]

// Every service says who pays for it.
has(entity.metadata.labels) && "cost-center" in entity.metadata.labels
```

A boundary rule keeps what is inside one part of the hierarchy from
depending on what is outside it:

```yaml
apiVersion: validation.kigumi/v1
kind: ValidationRule
metadata: {name: payments-boundary, namespace: kigumi-system}
spec:
  owner: group:default/platform
  match: {kinds: [component], within: [domain:payments]}
  # Another component only through an API: no dependsOn outside the domain.
  expression: >-
    entity.relations.filter(r, r.type == "dependsOn" && r.targetRef.startsWith("component:"))
    .all(r, within(r.targetRef, "domain:payments"))
  message: depends on a component outside the payments domain; use its API
```

What an entity sent is inside is as the catalog sends it with the entity
(in a change, as the change places it); what any other is inside, as the
catalog's hierarchy says (catalog.v1 listAncestors), read only while a
rule calls `within`. While it is unavailable such a rule fails closed, and
an entity the catalog has not read yet is a warning in a change.

The catalog's Environments are read only while a rule calls `tier`. While
checking a change (`kigumi catalog validate --server`), the Environments in
the change count over the catalog's, so a change that adds an Environment
and what runs in it checks as one; an Environment neither has is a
warning there, since it may come in another change, and an error once
loaded.

## When rules apply

The plugin reads the rules from the catalog at most every 10 seconds, and
the catalog asks its validators again whenever it loads and every minute,
so a merged rule shows on the entities it fails within a minute. Until the
catalog has once listed every rule, the plugin answers `503`: checking
without a rule that is still loading would pass what it fails. The catalog
shows that as a problem, and asks again.

## Changing a rule

Checking a change (`kigumi catalog validate --server`) applies its rules
as they would be once merged: a new rule checks the rest of the change, a
changed one checks it in place of the catalog's, and one that cannot be
applied, such as an expression that does not compile, takes the catalog's
out, as merging it would. Loading applies the catalog's rules only.

Each rule the change adds or changes also says what it would newly fail
among the entities already in the catalog, as a warning on the rule:

```text
rules.yaml:1: warning: validationrule.validation.kigumi:kigumi-system/services-name-environment:
  merged, this rule would newly fail 40 entities now in the catalog, 38 as errors and 2 as
  warnings: 35 in default, 5 in team-a. To let their owners fix them first, merge it with
  severity warning and make it an error later. (catalog-validation)
```

Newly is what passes it now, or fails it with a warning that would be an
error: a rule changed only in its wording says nothing. The entities in the
change are left out, as they are checked as proposed. It names counts and
namespaces, never entities, since whoever reads the pipeline's log may not
read them; the entities show their problems once it merges. It is a
warning, so reviewers decide: a rule that would fail many teams' entities
rolls out as a `warning` first, then becomes an `error` once they are
fixed. At most 20000 entities are tried, which it says.

The catalog sends the plugin the entities of the kinds the catalog's rules
check, so a change's rule for a kind no rule checks yet checks that kind's
entities in the change only once it is merged; it still says what it would
fail in the catalog. A rule deleted in a change still applies to the
change, as the check sees no deletion. The catalog checks a change in
batches of 1000 entities, and a rule applies to those in its own batch.

## Configuration

| Key | Default | Description |
|---|---|---|
| `globalNamespaces` | none | Namespaces whose rules apply to every namespace, such as `kigumi-system`; a rule anywhere else applies to its own namespace only. A rule here binds the whole catalog, so give write access to these namespaces (repository permissions, CODEOWNERS, RBAC) only to those who run kigumi. `default` is refused: anyone may add entities there. |

## Metrics

The plugin serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="catalog-validation"`, and [the SDK's metrics](../sdk/README.md#the-sdks-metrics) too. What the catalog shows of its problems is the catalog's `catalog_problems`.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `catalog_validation_validations_total` | counter | `mode` (`load`, `check`) | entity-validator.v1 validate requests: `load` as the catalog loads, `check` for a change the catalog is asked to check before it is merged |
| `catalog_validation_validation_duration_seconds` | histogram | `mode` | How long a validate request takes |
| `catalog_validation_entities_validated_total` | counter | `mode` | Entities sent to be validated |
| `catalog_validation_problems_total` | counter | `mode`, `severity` (`error`, `warning`) | Problems found; in `check`, what changes were told to fix |
| `catalog_validation_rule_evaluations_total` | counter | `result` (`pass`, `fail`, `error`) | A rule checked against an entity it applies to; `error` is a rule that could not tell, such as a field of the wrong type, and fails closed |
| `catalog_validation_rules` | gauge | `state` (`applied`, `invalid`) | ValidationRules in the catalog; an `invalid` one is not applied until it is fixed |

## Development

```sh
make build   # bin/catalog-validation and bin/plugin.yml
make test
```
