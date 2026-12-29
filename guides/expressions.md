# Expressions

Some config and catalog fields take a small expression. There are two kinds:

- **A condition** decides something, such as whether a rule applies. It is written in [CEL](https://cel.dev): `entity.spec.owner == "dev"`.
- **A template** fills in text from an entity: `{namespace}/{name}`.

kigumi runs no Python or JavaScript of yours on the server. For more than this, use a workflow.

## Where you can use them

| Where | What it does | Language |
|---|---|---|
| A policy or role binding's `when` (permission-rbac) | Decides whether the rule applies | [CEL](#conditions-cel) |
| A ValidationRule's `spec.expression` (catalog-validation) | Decides whether an entity passes | [CEL](#conditions-cel) |
| A Scorecard check's `expression` and `when` (scorecards) | Decides whether an entity passes the check, and whether it is for it | [CEL](#conditions-cel) |
| A DefaultRule's `spec.when` (catalog-defaults) | Decides whether the rule fills an entity in | [CEL](#conditions-cel) |
| A trigger's `when` (workflows) | Decides whether a change starts a run | [CEL](#conditions-cel) |
| A selector's `filter`, such as in an entity tab's `match` or a Workflow's entity field | Decides whether an entity is selected | [CEL](#selector-filters) |
| A DefaultRule's `spec.set` | The value of a field that was left out | [Template](#templates) |
| A Workflow's `spec.labels`, and workflow-dagu's `labels` | The labels of a run, so that its entity can find it | [Template](#templates) |
| A Workflow's `spec.prefill`, a field's `where` and `params`, and a trigger's `with` | Form fields filled in, or what they offer | [Template](#templates) |
| What a workflow writes, such as a new repository | Your own tool, such as gomplate or cookiecutter | [Your own](../workflow-dagu/docs/writing-dags.md#templates) |

To say which entities something is about, such as in `match` or `targets`, use an [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors). [Pickers](pickers.md#the-entity-selector) has examples.

## Conditions (CEL)

A condition gives true or false:

```
ref(resource.spec.owner, "group") in user.groups     a policy: the user's group owns it
activeDuring("kigumi-system/change-freeze")          a policy: during a Schedule
has(entity.spec.environment)                         a validation rule
```

The [functions](#functions) are the same everywhere, except that DefaultRules don't have `tier` and `within`. The variables depend on where you write it:

| Where | Variables, and what happens on an error |
|---|---|
| Policies | [Conditions](../permission-rbac/docs/conditions.md). They also have `activeDuring`. |
| Validation rules | `entity`. See [catalog-validation](../catalog-validation/README.md#expressions). |
| Scorecards | `entity`, `facts` and `now`. An error makes the check unknown. See [scorecards](../scorecards/README.md#expressions). |
| Default rules | `entity`. See [catalog-defaults](../catalog-defaults/README.md#conditions). |
| Triggers | `trigger` and `entity`. See [Triggers](../workflows/docs/triggers.md#choose-which-changes-count). |
| Selector filters | `entity` and `user`. See [below](#selector-filters). |

An expression that costs too much to run fails.

### Functions

These are CEL's [standard functions](https://github.com/google/cel-spec/blob/master/doc/langdef.md#list-of-standard-definitions), its [string functions](https://pkg.go.dev/cel.dev/cel-go/ext#Strings), and kigumi's own `ref`, `tier` and `within`.

Every example is true of this component:

```yaml
kind: Component
metadata:
  name: payments-prod
  namespace: default
  labels: {cost-center: cc-42}
  tags: [go, pci]
spec:
  owner: dev
  environment: prod      # an Environment of tier production
```

<!-- functions: each example is run by go test in sdk/go/celx -->
| Function | Gives | Example |
|---|---|---|
| `has(x.f)` | whether a field is there. Reading one that isn't is an error | `has(entity.spec.environment)` |
| `x.?f.orValue(d)` | a field, or `d` when it is not there | `entity.spec.?lifecycle.orValue("none") == "none"` |
| `in` | whether a list has a value, or a map a key | `"pci" in entity.metadata.tags && "cost-center" in entity.metadata.labels` |
| `size(x)` | the length of a string, list or map | `size(entity.metadata.name) <= 63` |
| `startsWith(s)` | whether a string starts with `s` | `entity.metadata.name.startsWith("payments-")` |
| `endsWith(s)` | whether a string ends with `s` | `entity.metadata.name.endsWith("-prod")` |
| `contains(s)` | whether a string has `s` in it | `entity.spec.owner.contains("dev")` |
| `matches(re)` | whether a string has a match of an [RE2](https://github.com/google/re2/wiki/Syntax) regular expression. Use `^` and `$` to match all of it | `entity.metadata.name.matches("^[a-z][a-z0-9-]*-prod$")` |
| `exists(v, p)`, `all(v, p)`, `exists_one(v, p)` | whether `p` holds for some, every or exactly one item of a list, or key of a map | `entity.metadata.tags.all(t, t.matches("^[a-z]+$"))` |
| `filter(v, p)`, `map(v, f)` | the items for which `p` holds; each item made into `f` | `entity.metadata.tags.filter(t, t != "go").map(t, t.upperAscii()) == ["PCI"]` |
| `lowerAscii()`, `upperAscii()` | a string in lower or upper case | `entity.kind.lowerAscii() == "component"` |
| `split(sep)`, `join(sep)` | a string split into a list; a list of strings joined | `entity.metadata.name.split("-")[0] == "payments"` |
| `replace(old, new)` | a string with every `old` replaced | `entity.metadata.name.replace("-prod", "") == "payments"` |
| `trim()` | a string without the spaces around it | `" payments ".trim() == "payments"` |
| `indexOf(s)`, `lastIndexOf(s)`, `substring(start, end)`, `charAt(i)` | where `s` is, from 0, or -1; part of a string; one character | `entity.metadata.name.substring(0, entity.metadata.name.indexOf("-")) == "payments"` |
| `format(list)` | a string with `%s`, `%d` and the like filled in, in order | `"%s/%s".format([entity.metadata.namespace, entity.metadata.name]) == "default/payments-prod"` |
| `strings.quote(s)`, `reverse()` | a string quoted as CEL writes it; a string backwards | `size(strings.quote("prod")) == 6 && "prod".reverse() == "dorp"` |
| `int(x)`, `string(x)`, `double(x)` | a value converted | `int("42") + 1 == 43` |
| `timestamp(s)`, `duration(s)` | a time, as in RFC 3339; a length of time, such as `"90m"`. You can compare and add them | `timestamp("2027-01-01T00:00:00Z") + duration("24h") == timestamp("2027-01-02T00:00:00Z")` |
| `ref(s, defaultKind)` | a ref [in full](#ref-tier-and-within) | `ref(entity.spec.owner, "group") == "group:default/dev"` |
| `tier(e)`, `tier(s)` | the [tier](#ref-tier-and-within) of an entity, or of the Environment a ref names | `tier(entity) == "production" && tier("prod") == "production"` |
| `within(e, s)`, `within(r, s)` | whether an entity, or the one a ref names, is [inside](#ref-tier-and-within) the entity `s` names, at any depth | `within(entity, "domain:commerce") && !within("system:billing", "domain:other")` |
<!-- /functions -->

### `ref`, `tier` and `within`

- **`ref(s, defaultKind)`** writes a ref in full, so that you can compare it. `dev` becomes `group:default/dev`. A missing kind becomes `defaultKind`, and a missing namespace becomes `default`.
- **`tier`** is `production`, `staging`, `testing`, `development` or `other`. An Environment has its own tier. Any other entity has that of the Environment in its `spec.environment`, or `""` without one.
- **`within`** follows what an entity is part of, up to the top: `domain`, `system`, `subdomainOf`, `subsystemOf`, `subcomponentOf`, and a group's `parent`. An entity isn't inside itself. Write refs with their kind. For a boundary rule, ask it of what an entity depends on.

### Selector filters

When the fields of an [entity selector](pickers.md#the-entity-selector) can't say what you need, add a `filter`. The entity must then match the other fields, and the filter must be true:

<!-- filters: each example is run by go test in sdk/go/entitymatch -->
| Selects | `filter` |
|---|---|
| a service in the EU | `entity.spec.type == "service" && entity.spec.region.startsWith("eu-")` |
| one with a dependency | `entity.relations.exists(r, r.type == "dependsOn")` |
| one in a production environment | `tier(entity) == "production"` |
| one whose dependencies are all in the domain commerce | `entity.relations.filter(r, r.type == "dependsOn").all(r, within(r.targetRef, "domain:commerce"))` |
| one my groups own | `user != null && ref(entity.spec.owner, "group") in user.groups` |
<!-- /filters -->

It has two variables:

- **`entity`** is the entity as the user can see it. What a closed catalog hides from them isn't there.
- **`user`** is `{ref, groups}`. It is `null` for guests, and when there is no user, so write `user != null && ...`. The groups are those of `my-groups`, and `groupDepth` adds their parents.

**A filter fails closed.** An entity isn't selected when the filter fails on it, such as by reading a field it doesn't have. The other entities still are. The cost of a filter is limited to 10000.

**A filter that can't work is refused.** This is one that doesn't compile, or doesn't give true or false. The catalog answers `bad_selector`. In a Workflow, layout or extension, it shows as a problem.

You can also use a filter inside `not`. You can't use one in a URL, so `<kigumi-picker>` has no attribute for it.

**Some places refuse filters,** because they can't tell what the user sees:

- `match` of a ValidationRule. Use its `expression`.
- `match` of a DefaultRule. Use its `when`.
- The entity tabs of docs, catalog-api-docs and calendar.
- `match` in the config of workflows and workflow-dagu.

## Templates

A template is text with fields in braces: `{name}`, `{namespace}/{name}`, `svc-{spec.type}`.

<!-- fields: made by go test -update in sdk/go/entitytemplate -->
| Field | Value |
|---|---|
| `{name}` | the entity's name |
| `{namespace}` | its namespace, `default` when it has none |
| `{kind}` | its kind, lowercase, such as `component` |
| `{spec.<path>}` | text in its spec, with dots to go deeper: `spec.type`, `spec.profile.email` |
| `{labels.<key>}` | a label's value |
| `{annotations.<key>}` | an annotation's value, such as `annotations.kigumi/created-by` |
| `{values.<field>}` | what a form has in a field |
| `{trigger.<field>}` | what a Workflow's trigger tells its run, such as [`trigger.sha`](#trigger-fields) |
| `{entities.<field>.<field above>}` | a field above, of the entity picked in a form's field: `entities.SERVICE.spec.system`, `entities.SERVICE.labels.team` |
<!-- /fields -->

`values`, `entities` and `trigger` work only in some places:

| Field | Where |
|---|---|
| `values` | Workflow and workflow-dagu labels, and a Workflow field's `where` |
| `entities` | The same places. The field must take one entity, and not `discover`. |
| `trigger` | A trigger's `with` |

`{entities.SERVICE.spec.system}` reads the entity picked in `SERVICE`, as the person sees it. It never reads on from there to another entity. See [Fields that depend on others](workflow-fields.md#fields-that-depend-on-others).

### Trigger fields

| Field | Is |
|---|---|
| `trigger.event` | `push`, `pullRequest`, `tag`, `image`, `workflowRun`, or the type of a delivery event, such as `service.deployed` |
| `trigger.repository` | The Repository's ref |
| `trigger.ref` | The branch or tag |
| `trigger.sha`, `trigger.before` | The commit, and the one before the push |
| `trigger.number` | The pull request's number |
| `trigger.actor` | Who did it: their login on the git host |

Delivery events, images and other Workflows have [their own fields](../workflows/docs/triggers.md#what-a-run-is-told), such as `trigger.entity` and `trigger.environment`.

### Pipes

A pipe changes the value. You can use several, from left to right:

| Template | Gives |
|---|---|
| `{values.SERVICE\|name}` | `receipts` from `component:default/receipts` |
| `{values.SERVICE\|name\|slug}` | A name that Kubernetes takes |
| `{values.TEAM\|name\|snakecase\|uppercase}` | A name for an environment variable |

<!-- pipes: made by go test -update in sdk/go/entitytemplate -->
| Pipe | Value |
|---|---|
| `\|name` | the name in an entity ref: `receipts` of `component:default/receipts` |
| `\|namespace` | its namespace, `default` when it has none |
| `\|kind` | its kind, lowercase, and no value when the ref has none, such as `dev` |
| `\|trim` | the value without spaces at either end |
| `\|lowercase` | the value in lowercase |
| `\|uppercase` | the value in uppercase |
| `\|titlecase` | words, split at `-`, `_`, `.` and spaces, each with a capital first letter: `payments-api` is `Payments Api`, `API-gateway` is `API Gateway` |
| `\|snakecase` | lowercase, with `_` in place of anything but letters and digits, and none at either end: `payments-api` is `payments_api` |
| `\|slug` | the same with `-`, at most 63 characters, as names in Kubernetes: `Payments API v2` is `payments-api-v2` |
| `\|first:<n>` | the first n characters: `{x\|first:3}` of `payments` is `pay` |
| `\|last:<n>` | the last n characters: `{x\|last:4}` of `payments` is `ents` |
| `\|before:<text>` | what is before the first `<text>`, and no value when it isn't there: `{x\|before:@}` of `alice@corp.com` is `alice` |
| `\|after:<text>` | what is after the first: `{x\|after:@}` of `alice@corp.com` is `corp.com` |
| `\|beforelast:<text>` | what is before the last: `{x\|beforelast:/}` of `org/sub/repo` is `org/sub` |
| `\|afterlast:<text>` | what is after the last: `{x\|afterlast:.}` of `report.tar.gz` is `gz` |
<!-- /pipes -->

- **`<n>`** is 1 to 1000. **`<text>`** is 1 to 64 characters, without `{`, `}` or `|`.
- **`before` and `after`** cut at the first match, and `beforelast` and `afterlast` at the last. For the part in between, use two: `{x|beforelast:/|afterlast:/}` of `org/sub/repo` is `sub`.
- **`name`, `namespace` and `kind`** need the value to be one ref. A short one, such as `dev` or `team-a/payments`, works too, but has no kind.

There are no defaults, conditions, lists or lookups. For those, use [CEL](#conditions-cel), or your engine's own tools with the run's values (`KIGUMI_VALUES`).

### When a field has no value

The whole template then has no value. A run leaves such a label out, and a form leaves the field for the user to fill in.

These count as no value:

- a field that isn't there, or is empty
- a number, list or map: `spec.<path>` reads only text
- an entity the person can't read
- a pipe that leaves nothing, such as `slug` of `--`
- `name`, `namespace` or `kind` of something that isn't one ref, such as several values

### What isn't allowed

- An unknown field or pipe
- A `{` or `}` without the other. A template can't contain a brace as text.
- More than 1000 characters
- For a label in Dagu, anything but letters, digits, `_`, `.`, `/` and `-`. Dagu makes labels lowercase.

## In your own plugin

In Go, use [`celx`](../sdk/docs/catalog.md#celx) for conditions and [`entitytemplate`](../sdk/docs/catalog.md#entitytemplate) for templates.
