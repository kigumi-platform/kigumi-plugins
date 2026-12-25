# catalog-defaults

Fills in what the authors of catalog entities left out, by rules you write as code. A rule can take an `env` label from the namespace (`payments-prod` gives `prod`), set a default lifecycle, or make a runbook link from the name.

A rule is a `DefaultRule` entity, reviewed like any other change. It works for every source: git, files or another plugin's.

## Quick start

Add the plugin, and tell the catalog about the kind:

```yaml
plugins:
  - name: catalog
    config:
      extraKindSchemas: [../catalog-defaults/schemas]   # DefaultRule
      globalNamespaces: [kigumi-system]   # only the platform's owners write here
  - name: catalog-defaults
    run: ./catalog-defaults/bin/catalog-defaults
```

Then add a rule to your catalog:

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

A component `receipts` in `payments-prod` now gets `env: prod` and `lifecycle: production`, where its file has neither. One in `default` gets nothing, since that namespace has no `-`.

## What it does and doesn't do

- **It only fills gaps.** A value in the file always stays. A rule is a default, never an override.
- **People can see it.** The entity's page marks each filled-in field, with the plugin and rule. The file in git doesn't change.
- **It never fills in rules or policies.** Kinds in a group ending in `.kigumi`, such as `Policy` and `DefaultRule` itself, stay as written.

What the catalog does with the answers, and what happens when this plugin is down, is in [Entity defaults](../catalog/docs/defaults-and-checks.md#entity-defaults).

## DefaultRule

| Field | Description |
|---|---|
| `spec.owner` | Who answers for the rule, a group or a user (`user:<name>`). Required. |
| `spec.match` | Which entities it fills in: an [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors), with [some fields left out](#what-a-match-cant-use). Required. |
| `spec.match.kinds` | 1 to 20 kinds, in lower case. Write a kind that isn't built in with its group. Required. |
| `spec.when` | A [condition](#conditions) in CEL. The rule fills in only entities it is true for. Up to 2000 characters. |
| `spec.set` | What to fill in, in the shape of the entity. Up to 100 fields. Required. |
| `spec.set.metadata` | `labels`, `annotations`, `title`, `description`, `tags`, `links` and `access`. |
| `spec.set.spec` | Any field of the spec, at any depth, such as `lifecycle` or `profile.email`. |

In `set`, a map goes a level deeper, and a string is a [template](#templates). A number, a bool or a list is filled in as written.

### When a rule is wrong

The problem shows on the rule, in the catalog.

- **The whole rule isn't applied** when a template doesn't parse, `when` doesn't compile, or `match` is wrong. It fills in nothing until you fix it.
- **Only that field is left out** when `set` names one that can't be filled in, such as `kind`, `metadata.name` or `metadata.namespace`. The same goes for a `null`, and for a label or annotation that isn't a string.

### What a match can't use

A rule is applied before the catalog has worked out relations, and for no one in particular. So `match` can't have:

- `me` or `my-groups`;
- `tiers`, `problems` or `within`;
- `owners`, `systems`, `environments` or `relations`;
- `filter`: use `when` instead.

A rule with one of these, or with a field a selector doesn't have, isn't applied.

To match a ref field, use `fields` with the full ref:

```yaml
match:
  kinds: [component]
  fields: {spec.owner: "group:default/payments"}
```

A kind without its group would match nothing, so that rule isn't applied either. Naming a kind of rules or policies gives a warning.

## Templates

A string in `set` can hold fields of the entity in braces, each with optional pipes:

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

A service `payments-api` in the system `payments` gets these, each only where it has none:

- the title `Payments Api`;
- the runbook `https://runbooks.example.com/payments/payments-api`;
- the tag `service`, and `tier: 2`.

A service in no system gets no runbook, but still gets the rest.

You can use `name`, `namespace`, `kind`, `spec.<path>`, `labels.<key>` and `annotations.<key>`. [Templates](../guides/expressions.md#templates) lists the pipes.

- **A field the entity lacks fills in nothing.** `{labels.team}` sets nothing on an entity without a `team` label. That is no error. An empty value, or one that isn't a string, counts as lacking.
- **Templates read the file's values,** not what other rules fill in.
- **Write no spaces around `|`:** `{namespace | afterlast:-}` does not parse.
- **You can't write a brace as text.** Any string with `{` or `}` is a template.

## Conditions

`when` is a [CEL](https://cel.dev) expression over `entity`, the entity as its file has it, with full refs and no relations:

```cel
// Only what lives in a <team>-<env> namespace.
entity.metadata.namespace.contains("-")

// Only what names no system yet.
!has(entity.spec.system)

// Only services of the payments team.
entity.spec.?owner.orValue("") == "group:default/payments"
```

It has [the functions every kigumi expression has](../guides/expressions.md#functions), except `tier` and `within`. The catalog doesn't know yet where an entity runs or what it is inside, and a default can still set that. Read `entity.spec.?environment` or `entity.spec.?system` instead. A `when` that calls one of the two isn't applied.

Reading a field that isn't there is an error. Write `has(entity.spec.system)`, or `entity.spec.?lifecycle.orValue("")`.

When `when` errors for an entity, or gives no bool, the rule leaves that entity alone. A warning on the rule tells how it failed, but not for which entities. An expression can cost at most 10000.

## Who can fill in what

A rule fills in the entities of its own namespace. A rule in one of the catalog's [`globalNamespaces`](../catalog/README.md#global-namespaces) fills in every namespace. Put the platform's rules there, and let only the platform's owners write to it.

So a team can give its own entities defaults, but never another team's. A team's rule that names other namespaces in `match.namespaces` gets a warning.

Only a global rule can set the fields that decide who can see or own an entity:

- **`spec.owner` and `metadata.access`** are an error on a team's rule. Its other fields still apply.
- **Other refs that give access or decide a tier,** such as a group's `spec.members` or a component's `spec.environment`, are refused by the catalog. The problem shows on the entity. See [the full list](../catalog/docs/defaults-and-checks.md#fields-only-global-rules-can-fill-in).

## Which rule wins

Two rules can fill in the same field, or one a field inside the other's, such as `spec.links` and `spec.links.docs`. One wins:

1. A rule in the entity's own namespace beats a global one. A team can refine the platform's defaults.
2. Within each, the first by ref wins, `defaultrule.defaults.kigumi:<namespace>/<name>`.

The rule that loses gets a warning for each field and winner:

```text
spec.lifecycle comes from rule defaultrule.defaults.kigumi:team-a/lifecycle instead, on the entities both fill in
```

Leave the field out of one of them, or narrow its match. A field the entity has itself is not a loss.

Warnings never name or count the entities. The catalog sends them in batches, and shows a warning that every batch repeats only once.

## See what a rule would change

A merged rule applies with the catalog's next load. To see its effect first, check the file:

```sh
kigumi catalog validate --server https://kigumi.example.com rules.yaml
```

```text
rules.yaml:9: note: defaultrule.defaults.kigumi:kigumi-system/team-label (catalog-defaults) would fill 12 fields and stop filling 3 on 8 entities in the catalog, such as component:default/a, component:default/b, component:default/c and 5 more
```

The note never fails the check. It counts only entities your token can read.

## Configuration

None. The rules are catalog entities, and `globalNamespaces` is set on the catalog, which sends it along. Any key under this plugin's `config` fails at start.

## Metrics

The plugin serves its metrics to core, which adds them to `/_kigumi/metrics` with `plugin="catalog-defaults"`. It also serves [the SDK's](../sdk/README.md#the-sdks-metrics).

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `catalog_defaults_requests_total` | counter | `mode` (`load`, `check`) | entity-defaults.v1 requests: `load` as the catalog loads, `check` for a change the catalog is asked to check |
| `catalog_defaults_request_duration_seconds` | histogram | `mode` | How long a request takes, its templates and whens included |
| `catalog_defaults_entities_total` | counter | `mode` | Entities sent to be filled in |
| `catalog_defaults_fields_filled_total` | counter | `mode` | Fields the rules filled in |
| `catalog_defaults_when_errors_total` | counter | `mode` | Rules whose `when` failed, once for each request and way of failing. Such a rule fills in nothing there |
| `catalog_defaults_problems_total` | counter | `mode` | Problems answered, such as a rule not applied or a field another rule fills first |

## Development

```sh
make build   # bin/catalog-defaults and bin/plugin.yml
make test
```
