# Expressions

What you write in config and catalog files that kigumi works out for you, and in which language. There are two: CEL conditions, which decide, and field templates, which fill text in from an entity. kigumi has no scripting language: no Python or JavaScript runs on the server for you.

| Where | What it does | Language |
|---|---|---|
| permission-rbac `when` on a RoleBinding or a Policy's rule | decides whether the rule applies | [CEL](#conditions-cel) |
| catalog-validation a ValidationRule's `spec.expression` | decides whether an entity passes the rule | [CEL](#conditions-cel) |
| catalog-defaults a DefaultRule's `spec.when` | decides whether the rule fills an entity in | [CEL](#conditions-cel) |
| catalog-defaults a string in a DefaultRule's `spec.set` | the value a field the entity left out gets | [template](#templates) |
| workflow-dagu `labels` in config, a Workflow's `spec.labels` | the labels a run gets, so its entity can find it | [template](#templates) |
| a Workflow's `spec.prefill` (workflows) | form fields filled in from the entity the form is opened for | [template](#templates) |
| a selector's `filter`: an entity tab's, page layout's or tone's `match`, a Workflow's entity field, and catalog.v1 `queryEntities` | decides whether an entity the selector's other fields pick is selected | [CEL](#selector-filters) |
| what a workflow writes, such as a new repository | your tool, such as gomplate or cookiecutter, run by the workflow | [your own](../workflow-dagu/README.md#templates) |

Which entities something applies to, such as an entity tab's `match` or a Workflow's `spec.targets`, is an entity selector (kigumi's docs/catalog-entities.md, "Entity selectors"), not an expression; [Pickers](pickers.md#the-entity-selector) has examples of them.

## Conditions (CEL)

A `when` is a [CEL](https://cel.dev) expression that returns a bool, such as `ref(resource.spec.owner, "group") in user.groups`, `ownerDepth >= 0` or `activeDuring("kigumi-system/change-freeze")`, true while that [Schedule](../../kigumi/docs/catalog-entities.md#schedule) is. Its variables, its functions, its cost limit and how a missing field behaves are in [Conditions](../permission-rbac/docs/policies.md#conditions-cel) of the policy reference.

A ValidationRule's `expression` is CEL too, over the one variable `entity`, true when the entity passes, such as `has(entity.spec.environment)`; see [catalog-validation](../catalog-validation/README.md#expressions). The functions the two share, `ref` and `tier`, are one implementation, [`sdk/go/celx`](../sdk/README.md#celx), so they mean the same in both.

### Functions

Every CEL expression kigumi takes, a policy's `when` or a ValidationRule's `expression`, has the same functions: CEL's [standard ones](https://github.com/google/cel-spec/blob/master/doc/langdef.md#list-of-standard-definitions), its [strings extension](https://pkg.go.dev/cel.dev/cel-go/ext#Strings) and kigumi's `ref` and `tier`, one implementation for every plugin ([`sdk/go/celx`](../sdk/README.md#celx)). The examples below are true of a component `payments-prod`, in namespace `default`, owned by `dev`, tagged `go` and `pci`, labelled `cost-center: cc-42` and in the Environment `prod`, a production one; a test runs each.

<!-- functions: each example is run by go test in sdk/go/celx -->
| Function | Gives | Example |
|---|---|---|
| `has(x.f)` | whether a field is there; reading one that is not is an error | `has(entity.spec.environment)` |
| `x.?f.orValue(d)` | a field, or `d` when it is not there | `entity.spec.?lifecycle.orValue("none") == "none"` |
| `in` | whether a list has a value, or a map a key | `"pci" in entity.metadata.tags && "cost-center" in entity.metadata.labels` |
| `size(x)` | the length of a string, list or map | `size(entity.metadata.name) <= 63` |
| `startsWith(s)` | whether a string starts with `s` | `entity.metadata.name.startsWith("payments-")` |
| `endsWith(s)` | whether a string ends with `s` | `entity.metadata.name.endsWith("-prod")` |
| `contains(s)` | whether a string has `s` in it | `entity.spec.owner.contains("dev")` |
| `matches(re)` | whether a string matches an [RE2](https://github.com/google/re2/wiki/Syntax) regular expression anywhere; anchor it with `^` and `$` for all of it | `entity.metadata.name.matches("^[a-z][a-z0-9-]*-prod$")` |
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
| `timestamp(s)`, `duration(s)` | a time, from RFC 3339; a length of time, such as `"90m"`; compare and add them | `timestamp("2027-01-01T00:00:00Z") + duration("24h") == timestamp("2027-01-02T00:00:00Z")` |
| `ref(s, defaultKind)` | an entity ref as catalog.v1 writes it in full: a ref without a kind takes `defaultKind`, without a namespace `default` | `ref(entity.spec.owner, "group") == "group:default/dev"` |
| `tier(e)`, `tier(s)` | an entity's tier, `production`, `staging`, `testing`, `development` or `other`: an Environment's own, else that of the Environment its `spec.environment` names, else `""`; or that of the Environment a ref names | `tier(entity) == "production" && tier("prod") == "production"` |
| `within(e, s)`, `within(r, s)` | whether an entity, or the entity a ref names, is inside the entity `s` names at any depth: what its `partOf` and `childOf` relations reach (`domain`, `system`, `subdomainOf`, `subsystemOf`, `subcomponentOf`, a group's `parent`), followed to the top; not itself. Refs name their kind; for a boundary rule, ask it of what an entity depends on | `within(entity, "domain:commerce") && !within("system:billing", "domain:other")` |
<!-- /functions -->

Each plugin adds its own: permission-rbac `activeDuring` and the variables of [its conditions](../permission-rbac/docs/policies.md#conditions-cel), catalog-validation the variable `entity` ([rules](../catalog-validation/README.md#expressions)).

### Selector filters

An [entity selector](pickers.md#the-entity-selector) may have a `filter`, a CEL expression for what its other fields cannot say: a field's value compared with another, a count, a test on a list. It must be true of the entity, as well as every other field of the selector. It has the [functions](#functions) above and two variables: `entity`, the entity as catalog.v1 answers it, as the user making the request may see it, so what a closed catalog hides from them is not there, and `user`, `{ref, groups}` of the verified caller, the groups as `my-groups` takes them (`groupDepth` widens them), or `null` for a call without a user or for a guest, so write `user != null && ...` where that matters. Its cost is limited to 10000, as every expression here is.

A filter fails closed. When it errors for an entity, as reading a field the entity does not have does, costs too much or is not a bool, that entity is not selected; the query is still answered, with the entities it did select. One that does not compile, or whose type is not a bool, is refused where the selector is read: `bad_selector` for catalog.v1, and a problem with the Workflow, the layout or the extension. A filter may be in an entry of `not`. It is part of a selector in a body or a file, never of its query-string form, which a page or a link can write: a `<kigumi-picker>` has no attribute for one.

<!-- filters: each example is run by go test in sdk/go/entitymatch -->
| Selects | `filter` |
|---|---|
| a service in the EU | `entity.spec.type == "service" && entity.spec.region.startsWith("eu-")` |
| one with a dependency | `entity.relations.exists(r, r.type == "dependsOn")` |
| one in a production environment | `tier(entity) == "production"` |
| one whose dependencies all stay in commerce, a boundary | `entity.relations.filter(r, r.type == "dependsOn").all(r, within(r.targetRef, "domain:commerce"))` |
| one my groups own, whoever the catalog calls them | `user != null && ref(entity.spec.owner, "group") in user.groups` |
<!-- /filters -->

Where a plugin cannot show the user's view of an entity, it refuses a selector that has a filter: catalog-validation's ValidationRule `match` (its `expression` is the place for CEL), catalog-defaults' DefaultRule `match` (its `when` is), the entity tabs of docs, catalog-api-docs and calendar, and workflows' own `match`es, and workflow-dagu's `match`. Each says so in its README.

## Templates

A template is text with fields in braces, filled in from a catalog entity: `{name}`, `{namespace}/{name}`, `svc-{spec.type}`.

<!-- fields: made by go test -update in sdk/go/entitytemplate -->
| Field | Value |
|---|---|
| `{name}` | the entity's name |
| `{namespace}` | its namespace, `default` when it has none |
| `{kind}` | its kind, lowercase, such as `component` |
| `{spec.<path>}` | a string in its spec, with dots into nested maps: `spec.type`, `spec.profile.email` |
| `{labels.<key>}` | a label's value |
| `{annotations.<key>}` | an annotation's value, such as `annotations.kigumi/created-by` |
| `{values.<field>}` | what the form gave a field, where a template is filled in for a run: workflow-dagu's labels and a Workflow field's `where` |
| `{trigger.<field>}` | what a Workflow trigger's run is told of the change that started it, in the trigger's `with`: `trigger.ref`, the branch or tag's short name; `trigger.sha`, the commit; `trigger.before`; `trigger.repository`, the Repository's ref; `trigger.event`, push, pullRequest, tag, image, workflowRun or a delivery event's type, such as service.deployed; `trigger.number`, a pull request's; `trigger.actor`, the git host's login; for a delivery event, `trigger.entity`, the entity it is about, `trigger.outcome`, `trigger.name`, `trigger.environment`, `trigger.artifactId`, `trigger.url` |
| `{entities.<field>.<field above>}` | a field above of the entity an entity field holds, read from the catalog as the person starting the run sees it: `entities.SERVICE.spec.system`, `entities.SERVICE.labels.team`; where `values` are, for a field that takes one entity and does not discover |
<!-- /fields -->

A field may be followed by pipes, each after a `|`, that change its value in turn, left to right: `{values.SERVICE|name}` is `receipts` of `component:default/receipts`, `{values.SERVICE|name|slug}` a name Kubernetes takes, `{values.TEAM|name|snakecase|uppercase}` an environment variable's name. `name`, `namespace` and `kind` take a part of the entity ref the value is; a short ref (`dev`, `team-a/payments`) has its parts too, but no kind.

<!-- pipes: made by go test -update in sdk/go/entitytemplate -->
| Pipe | Value |
|---|---|
| `\|name` | the name of the entity ref the value is: `receipts` of `component:default/receipts` |
| `\|namespace` | its namespace, `default` when it has none |
| `\|kind` | its kind, lowercase; no value when the ref has none, such as `dev` |
| `\|trim` | the value without spaces at either end |
| `\|lowercase` | the value in lowercase |
| `\|uppercase` | the value in uppercase |
| `\|titlecase` | words split at `-`, `_`, `.` and spaces, each with a capital first letter, joined by one space: `payments-api` is `Payments Api`, `API-gateway` is `API Gateway` |
| `\|snakecase` | lowercase, every run of characters other than `a-z` and `0-9` one `_`, none at either end: `payments-api` is `payments_api`, and `{x\|snakecase\|uppercase}` is `PAYMENTS_API` |
| `\|slug` | lowercase, every run of characters other than `a-z` and `0-9` one `-`, none at either end, at most 63 characters: a DNS label, as Kubernetes names take: `Payments API v2` is `payments-api-v2` |
| `\|first:<n>` | the first n characters, all of a shorter value: `{x\|first:3}` of `payments` is `pay`; n is 1 to 1000 |
| `\|last:<n>` | the last n characters: `{x\|last:4}` of `payments` is `ents`, and `{x\|first:5\|last:3}` is `yme`, the letters 3 to 5 |
| `\|before:<text>` | what comes before the first text in the value, no value when it has none: `{x\|before:@}` of `alice@corp.com` is `alice`; text is 1 to 64 characters, with no `{`, `}` or `\|` |
| `\|after:<text>` | what comes after the first text in the value, no value when it has none: `{x\|after:@}` of `alice@corp.com` is `corp.com`, `{x\|after:/}` of `org/repo` is `repo` |
| `\|beforelast:<text>` | what comes before the last text in the value, no value when it has none: `{x\|beforelast:/}` of `org/sub/repo` is `org/sub` |
| `\|afterlast:<text>` | what comes after the last text in the value, no value when it has none: `{x\|afterlast:/}` of `org/sub/repo` is `repo`, `{x\|afterlast:.}` of `report.tar.gz` is `gz` |
<!-- /pipes -->

- A field with no value, or an empty one, leaves the template without a value. What that means is up to where it is used: a label is left out, a prefilled field is left to the user.
- `spec.<path>` reads a string only; a number, list or map is no value.
- `entities.<field>.…` reads the entity a form's entity field holds, one hop and as the person sees it: `{entities.SERVICE.spec.system}`. It is offered where `values` are and the plugin reads those entities: a Workflow field's `where` ([Pickers](pickers.md#fields-that-depend-on-others)) and workflow-dagu's labels. The field must take one entity and not discover; an entity they may not read, or a field it lacks, is no value.
- `name`, `namespace` and `kind` are no value when the value is anything but one ref: an empty value, a multiple field's refs, or text that is not a ref. A pipe that leaves no value, such as `slug` of `--`, leaves the template without one.
- Pipes take no argument but the count of `first` and `last` and the literal text of `before`, `after`, `beforelast` and `afterlast`, and read nothing but the value. `before` and `after` cut at the first match, `beforelast` and `afterlast` at the last; together they reach one in between: `{x|beforelast:/|afterlast:/}` of `org/sub/repo` is `sub`. There are no defaults, replacements, lists (join, split), conditions or lookups: what needs them belongs in [CEL](#conditions-cel) or in the engine's own tools, which have the run's values (`KIGUMI_VALUES`).
- A field that is not one of these, a `{` without its `}` and a `}` without its `{` are errors, as is a template longer than 1000 characters. There is no escape: a template cannot hold a literal brace.
- Dagu lowercases label values, and takes only letters, digits, `_`, `.`, `/` and `-`: a label whose value has anything else is an error.

Plugins written in Go use the same templates through [`sdk/go/entitytemplate`](../sdk/README.md#entitytemplate).
