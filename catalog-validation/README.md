# catalog-validation

Checks catalog entities against rules you write as code: a field a kind must have, a naming pattern, the tiers a namespace can use.

A rule is a `ValidationRule` entity with a [CEL](https://cel.dev) expression, reviewed like any other change. The catalog shows each broken rule as a problem on the entity. In CI, `kigumi catalog validate --server` fails the change before it merges.

## Quick start

Add the plugin, and tell the catalog about the kind:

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

Then add a rule to your catalog:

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

Every service and database without an environment now has a problem with this message.

## What it does and doesn't do

- **It never blocks.** An entity that breaks a rule still loads, with a problem. An `error` fails `kigumi catalog validate`, so CI can stop the merge. A `warning` only shows.
- **It checks entities, not people.** Who can do what is up to [permission-rbac](../permission-rbac/README.md).

The two work together. A policy that stops runs on production reads an entity's `tier()`, which is only right when its `spec.environment` is. A rule can make sure that it is there.

## ValidationRule

| Field | Description |
|---|---|
| `spec.owner` | Who answers for the rule, a group or a user (`user:<name>`). Required. |
| `spec.match` | Which entities it checks: an [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors), with [some fields left out](#what-a-match-cant-use). Required. |
| `spec.match.kinds` | 1 to 20 kinds, in lower case. Write a kind that isn't built in with its group, such as `outgoingwebhook.notify.kigumi`. Required. |
| `spec.severity` | `error`, the default, fails `kigumi catalog validate`. `warning` only shows. |
| `spec.expression` | A CEL expression, true when the entity passes. Up to 2000 characters. Required. |
| `spec.message` | What is wrong and how to fix it, up to 300 characters. The field and the rule are shown beside it, so name neither. Required. |
| `spec.field` | The field it is about, as a dotted path such as `spec.environment`. |

A rule that can't be applied, such as one that doesn't compile, has a problem of its own. It checks nothing until you fix it.

### Which entities a rule checks

A rule checks the entities of its own namespace. A rule in one of [`globalNamespaces`](#configuration) checks every namespace. Put the platform's rules there, and let only the platform's owners write to it.

So a team can hold itself to a convention, but never another team. A team's rule that names other namespaces in `match.namespaces` gets a warning.

### What a match can't use

- `me` or `my-groups`, since a rule is checked for no one in particular.
- `tiers`: call `tier` in the expression.
- `problems`.
- `filter`: use the expression.

A rule with one of these isn't applied. Neither is one with a field a selector doesn't have, or a kind without its group, such as `webhook`.

`within`, such as `within: [domain:commerce]`, takes everything inside an entity, at any depth. It needs a catalog that sends what each entity is inside. With an older one, the rule fails on every entity it might check.

## Expressions

The expression reads `entity`, the entity as the catalog answers it, with full refs and relations:

```cel
// Names in production end in -prod.
tier(entity) != "production" || entity.metadata.name.endsWith("-prod")

// This namespace deploys to staging and development only.
tier(entity) in ["", "staging", "development"]

// Every service says who pays for it.
has(entity.metadata.labels) && "cost-center" in entity.metadata.labels
```

It has [the functions every kigumi expression has](../guides/expressions.md#functions). These are kigumi's own:

| Function | Gives |
|---|---|
| `ref(s, defaultKind)` | The full ref, as the catalog writes it. |
| `tier(entity)` | `production`, `staging`, `testing`, `development` or `other`. It is an Environment's own tier, else that of the Environment in `spec.environment`, else `""`. |
| `tier(ref)` | The tier of the Environment the ref names. |
| `within(entity, ref)` | Whether the entity is inside another, at any depth, through its domain, system, component or parent group. |
| `within(ref, ref)` | The same for an entity a ref names, such as a dependency. Refs name their kind. |

Reading a field that isn't there is an error. Write `has(entity.spec.environment)`, or `entity.spec.?environment.orValue("")`.

An expression that errors, or gives no bool, fails the entity and tells why. A gap is then seen, not passed. An expression can cost at most 10000.

### Boundary rules

Keep one part of the hierarchy from depending on another, except through an API:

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

If the catalog's hierarchy can't be read, a rule that calls `within` on another entity fails.

### Entities that come in the same change

When you check a change, `tier` and `within` read the change first, then the catalog. A change that adds an Environment and what runs in it checks as one.

An entity that neither has is a warning then, since it might come in another change. Once loaded, it is an error.

## When rules apply

A merged rule shows on the entities it fails within a minute. The plugin reads the rules at most every 10 seconds, and the catalog asks its validators on each load and every minute.

Until it has read every rule once, the plugin answers `503`, and the catalog shows that as a problem. Checking without a rule that is still loading would pass what it fails.

## Changing a rule

`kigumi catalog validate --server` applies the rules in your change as if they were merged:

- **A new rule** checks the rest of the change.
- **A changed rule** checks in place of the catalog's.
- **A rule that can't be applied** takes the catalog's out, as merging it would.

It also tells what each rule would newly fail in the catalog:

```text
rules.yaml:1: warning: validationrule.validation.kigumi:kigumi-system/services-name-environment:
  merged, this rule would newly fail 40 entities now in the catalog, 38 as errors and 2 as
  warnings: 35 in default, 5 in team-a. To let their owners fix them first, merge it with
  severity warning and make it an error later. (catalog-validation)
```

To roll out a rule that many teams would fail, merge it as a `warning` first. Make it an `error` once they have fixed their entities.

- "Newly" is what passes now, or what would turn from a warning into an error. A rule with only a new message shows nothing.
- Entities in the change are left out, since they are checked as proposed.
- You get counts and namespaces, never names. Whoever reads the CI log might not be allowed to see the entities.
- At most 20,000 entities are tried. If there are more, it says so.

What this check can't see:

- **A rule for a kind that no rule checks yet** doesn't check the entities of that kind in the same change. It still shows what it would fail in the catalog.
- **A deleted rule** still applies to the change.
- **A change of more than 1000 entities** is checked in batches, and a rule applies to those in its own batch.

## Configuration

| Key | Default | Description |
|---|---|---|
| `globalNamespaces` | none | Namespaces whose rules check every namespace, such as `kigumi-system`. A rule anywhere else checks only its own. |

A rule in a global namespace binds the whole catalog. Give write access to these namespaces only to the people who run kigumi, with repository permissions, CODEOWNERS and RBAC. `default` is refused: anyone can add entities there.

## Metrics

The plugin serves its metrics to core, which adds them to `/_kigumi/metrics` with `plugin="catalog-validation"`. It also serves [the SDK's](../sdk/README.md#the-sdks-metrics). The problems the catalog shows are in its own `catalog_problems`.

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
