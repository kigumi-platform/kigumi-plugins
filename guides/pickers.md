# Pickers

How a form field suggests values as the user types, and how to add one. A picker is a [`picker.v1`](../../kigumi/spec/capabilities/picker.v1/openapi.yml) provider's answer to "what can this field take?", asked for the signed-in user, so it offers only what that user may see. The page draws it with the shell's `<kigumi-picker>` element; plugins that want to suggest their own things provide `picker.v1`.

A picker is only for the user's convenience. Whoever receives the chosen value checks it again, whatever the picker offered, because a browser can send any value ([Who checks what](#who-checks-what)).

## Where pickers are used

| Where | Picker | Who answers |
|---|---|---|
| a Workflow's entity fields, on its form (workflows) | `source="workflows/field"`, with the Workflow and the field | workflows, which asks the catalog with the field's [selector](#the-entity-selector) |
| a Workflow's picker fields, on its form (workflows) | the field's own: `name` or `source`, with its `params` | whoever provides it, such as [picker-static](../picker-static/README.md) |
| the sessions page, to find a user (ui-shell) | `name="user"` | the catalog's `entity` picker |
| the tokens page, to filter by user or service account (auth-token) | `name="user"`, `name="serviceaccount"` | the catalog's `entity` picker |
| silences, to choose a group, one of your groups or a person (notifications) | `name="group"`, `source="catalog/entity"` with `relation="hasMember:me"`, `name="user"` | the catalog's `entity` picker |
| sandboxed extensions of entity pages (catalog) | any, [as below](#in-sandboxed-extensions) | whoever the page names |

The catalog provides `entity`, which suggests any entity the user may read and is narrowed by an entity selector; core's [named pickers](#named-pickers) `user`, `group` and `serviceaccount` are that picker with a `kind`. Workflows provides `field`. Any other plugin may provide its own.

## Using `<kigumi-picker>`

`shell.js` loads `picker.js`, which defines the element. It wraps an `<input>` and suggests values for it, from a picker named one of two ways: `name` for a [named picker](#named-pickers), or `source`, as `<plugin>/<id>`, with the element's other attributes as the picker's parameters. Set one, not both.

<!-- test: ui-shell -->
```html
<kigumi-picker name="user"><input name="approver" placeholder="Find a user"></kigumi-picker>
<kigumi-picker source="catalog/entity" kind="Component" owner="my-groups" type="service,website"><input name="service"></kigumi-picker>
```

The element's own attributes are these; any other attribute, except `data-*`, `aria-*` and the usual global ones such as `class` and `id`, is a parameter of the picker. HTML makes attribute names lowercase, so picker.v1 has parameter names in lowercase only, such as the entity picker's `group-depth`.

<!-- attributes: a test in ui-shell keeps this table to the element's ATTRS -->
| Attribute | Meaning |
|---|---|
| `name` | A named picker |
| `source` | A picker as `<plugin>/<id>` |
| `multiple` | Choose several: the chosen ones show as chips |
| `max` | Most values when `multiple`, 10 by default, at most 50 |
| `min` | Fewest values when `multiple`; the form does not submit with fewer |
| `required` | At least one value |
| `placeholder` | The box's hint, while nothing is chosen |
| `value` | The value to start with, comma-separated when `multiple` |
| `allow-custom` | With `multiple`, take what is typed when it is not a suggestion; with one value the input always takes what is typed |
| `disabled` | The box does not take input and the values are not sent |
| `readonly` | The values show, and cannot be changed |
| `limit` | How many suggestions per page, 8 by default, at most 50 |
| `depends` | Names of other controls in the same form, space-separated, whose values narrow what it offers, as [below](#fields-that-depend-on-others) |
<!-- /attributes -->

### Value

The wrapped input holds the value, so a form, a `FormData` or `input.value` reads one string. One value is a plain input holding the value, which one can also type; without the picker (an unknown name, a provider that is down) it is just a text field. With `multiple` the input becomes `type="hidden"` and holds the values comma-separated, such as `user:default/ana,user:default/bo`, and a text box takes its place on the page; a value never holds a comma, so one string is enough.

Values the page sets, with `value` or the input's own `value`, are named through the picker's `lookup`: `Bob` for `user:default/bob`, as a suggestion would show it. A value that does not exist, or that the user may not see, shows as missing; one they may see that the picker, with its parameters, would not offer now shows its name marked as not allowed ("Not offered here"). Either stays in the input until the user removes it; the server that takes it decides what to do. A picker without `lookup` shows the raw value.

<!-- test: ui-shell -->
```html
<kigumi-picker source="catalog/entity" kind="environment" value="environment:default/prod"><input name="environment"></kigumi-picker>
<kigumi-picker name="group" multiple max="3" min="1" allow-custom value="group:default/payments,group:default/platform"><input name="teams"></kigumi-picker>
```

The element also offers recents: the values the user picked before from this picker with these parameters, which the browser keeps per user (at most 8, values only) and names again through `lookup`, so one never shows a row the user may no longer pick: a recent that is missing, or not offered or allowed here now, is left out. They are kept only when the user is known and storage is not blocked.

### Starred

Rows a provider marks `starred` come first, under Starred, then the recents, then the rest; a value is listed once, so a starred one is never also a recent or in its group. The catalog's `entity` picker marks the user's [starred entities](../catalog/README.md#starred-entities), which they star on an entity's page: with nothing typed the first ten its parameters take, with text every starred match, before the better matches of the rest. The workflows plugin's field picker asks the catalog for them too (`queryEntities` with `starred`), so a Workflow's entity fields have them. Stars are kept on the server, per user; one of an entity the user may no longer read is shown nowhere.

### Preview

The marked row's `detail`, `disabled` reason and `href` show in a card under the list. The same card shows wherever a page shows an entity ref in a [`<kigumi-entity-ref>`](../ui-shell/docs/plugin-pages.md#kigumi-entity-ref), on hover or focus, from the catalog's `lookup` as the user, so it shows only what they may read:

<!-- test: ui-shell -->
```html
<kigumi-entity-ref ref="component:default/payments"><a href="/catalog/component/default/payments">payments</a></kigumi-entity-ref>
```

### Create new

A provider may list a `createHref` for a picker (a path or an http(s) URL). The element then ends the suggestions with a "Create new..." link, opened in a new tab, when nothing is suggested or nothing suggested is what was typed. It is no option: the arrow keys skip it, `Tab` reaches it. The catalog's `entity` picker has one when `pickerCreateHref` is configured.

### Keyboard and events

`↑` and `↓` mark a suggestion, `Enter` picks it and does not submit the form, `Escape` closes the list. With `multiple`, `Backspace` in an empty box removes the last value, `←` and `→` move between the chips, and `Delete` removes the one with the focus. The control is a combobox and says in a live region how many suggestions there are and what was added or removed.

`input` and `change` fire on the wrapped input as typing would; the `input` of a pick has `detail.kigumiPick: true`. `kigumi:pick` fires on the element with `{value, label, description?}` and `kigumi:remove` with `{value}`, both only for what the user did, not for a value the page set.

<!-- test: ui-shell -->
```js
const picker = document.querySelector("kigumi-picker[name=group]");
picker.addEventListener("kigumi:pick", (e) => console.log("picked", e.detail.value, e.detail.label));
picker.addEventListener("kigumi:remove", (e) => console.log("removed", e.detail.value));
picker.querySelector("input").addEventListener("change", (e) => console.log("now", e.target.value.split(",")));
```

### Several sources in one field

A field can draw its suggestions from several pickers at once, such as components and the repositories of another plugin in one box. Put a `<kigumi-picker-source>` for each inside the picker, and give the picker itself no `name` or `source` (if it has one anyway, the children win and the console warns). Each child has `source` or `name`, exactly as a picker would, and the parameters of its own source as its other attributes; `label` is the heading for its rows when the provider gives them no `group`, and what the field calls it when it fails. `label` is the child's own, never a parameter.

<!-- test: ui-shell -->
```html
<kigumi-picker multiple max="5">
  <kigumi-picker-source source="catalog/entity" kind="component" label="Components"></kigumi-picker-source>
  <kigumi-picker-source source="catalog/entity" kind="resource" owner="my-groups" label="My resources"></kigumi-picker-source>
  <kigumi-picker-source name="group"></kigumi-picker-source>
  <input name="targets">
</kigumi-picker>
```

- Every source is asked at the same time with the same text, each with its own parameters. The rows are listed in the order the sources are written, and each source's rows in the order its provider gives them (the rank is the provider's); a group is the `group` of the rows, else the child's `label`.
- A value is only the provider's string, so the form cannot tell which source gave it: sources in one field should give values that cannot be confused, such as entity refs and repository URLs. One value offered by two sources is listed by each.
- A source that fails, takes more than 5 seconds, or is not there or not allowed (`403`, `404`) shows one line, "Components is unavailable", at its place, which cannot be picked and is said in the live region; the others still show. A source's `notice` shows in its place when it has no rows. "Load more" asks the next page of every source that has one.
- A value is the string its provider gave, so two sources can give the same one. The field remembers which source it showed or picked a value from, and names the values it was given (`value`, the form) by asking every source's `lookup`: the first source, in the order written, that does not say missing names it, and it is missing only when all that answered say so. Give sources whose values cannot collide, such as different kinds, when it matters.
- Recents are kept for the whole set of sources (each one's source and parameters, sorted), so they do not change with the order the children are written in. `depends`, `limit`, the preview, icons and the keyboard work as for one source.
- The picker reads its children when it is connected: adding, removing or changing a `<kigumi-picker-source>` afterwards changes nothing. One child is the same as the picker with that source.

## The entity selector

An entity selector describes a set of catalog entities: `kinds`, `types`, `lifecycles`, `tiers`, owners, systems, relations, labels and so on, all of which must hold. Its fields, and what each one means, are in kigumi's [Entity selectors](../../kigumi/docs/catalog-entities.md#entity-selectors), the reference; this guide only shows it used. The catalog's `entity` picker takes it as query parameters, as attributes of the element, and a Workflow's entity field takes it as YAML; both are the same selector, so a value is offered exactly when the field takes it.

`me` and `my-groups` are the signed-in user, and the groups they are a direct member of (with `groupDepth`, their parent groups too). The catalog takes them from the caller's verified identity, never from a parameter, so a selector that uses them selects nothing when there is no user.

The examples are run against a small catalog, for the user alice, who is in the groups `payments` and `platform`. An entity's tier is that of the environment it is in.

<!-- fixture: read by go test in sdk/go/entitymatch -->
| Entity | Type | Lifecycle | Tier | Errors | Tags | Relations |
|---|---|---|---|---|---|---|
| `component:default/payments-api` | service | production | | 0 | pci | ownedBy group:default/payments; partOf system:default/checkout; inEnvironment environment:default/prod |
| `component:default/payments-web` | website | production | | 0 | | ownedBy group:default/payments; partOf system:default/checkout; inEnvironment environment:default/prod |
| `component:default/ledger` | service | deprecated | | 1 | pci | ownedBy group:default/finance; inEnvironment environment:default/prod |
| `component:default/search` | service | experimental | | 0 | | ownedBy group:default/platform; inEnvironment environment:default/staging |
| `component:default/tooling` | library | production | | 0 | | ownedBy group:default/engineering |
| `environment:default/prod` | | | production | 0 | | |
| `environment:default/staging` | | | staging | 0 | | |
| `environment:default/dev` | | | development | 0 | | |
| `group:default/payments` | | | | 0 | | hasMember user:default/alice; childOf group:default/engineering |
| `group:default/finance` | | | | 0 | | hasMember user:default/bob |
| `group:default/platform` | | | | 0 | | hasMember user:default/alice, user:default/bob |
| `group:default/engineering` | | | | 0 | | |
<!-- /fixture -->

<!-- selectors: each row is run by go test in sdk/go/entitymatch -->
| Want | In a Workflow's field | As attributes | Selects |
|---|---|---|---|
| Components owned by my groups | `entity: {kinds: [component], owners: [my-groups]}` | `kind="component" owner="my-groups"` | `component:default/payments-api`, `component:default/payments-web`, `component:default/search` |
| and by their parent groups | `entity: {kinds: [component], owners: [my-groups], groupDepth: 1}` | `kind="component" owner="my-groups" group-depth="1"` | `component:default/payments-api`, `component:default/payments-web`, `component:default/search`, `component:default/tooling` |
| Groups I'm a member of | `entity: {kinds: [group], relations: [{type: hasMember, targets: [me]}]}` | `kind="group" relation="hasMember:me"` | `group:default/payments`, `group:default/platform` |
| Production environments | `entity: {kinds: [environment], tiers: [production]}` | `kind="environment" tier="production"` | `environment:default/prod` |
| Components that run in production | `entity: {kinds: [component], tiers: [production]}` | `kind="component" tier="production"` | `component:default/payments-api`, `component:default/payments-web`, `component:default/ledger` |
| Components of the checkout system | `entity: {kinds: [component], systems: [checkout]}` | `kind="component" system="checkout"` | `component:default/payments-api`, `component:default/payments-web` |
| Services that are not deprecated | `entity: {kinds: [component], types: [service], not: [{lifecycles: [deprecated]}]}` | none: `not` has no attribute | `component:default/payments-api`, `component:default/search` |
| The same, by listing the lifecycles | `entity: {kinds: [component], types: [service], lifecycles: [production, experimental]}` | `kind="component" type="service" lifecycle="production,experimental"` | `component:default/payments-api`, `component:default/search` |
| Card-handling components with no errors | `entity: {kinds: [component], tags: [pci], problems: no-errors}` | `kind="component" tag="pci" problems="no-errors"` | `component:default/payments-api` |
<!-- /selectors -->

In attributes, a parameter takes comma-separated values of which any may match. One value is all an attribute can give: `label`, `annotation` and `field` (as `key=pattern`) and `relation` (as `type:target`) are repeated in a query string to add more, which an element cannot do, and `not` and `filter` have no query form at all. A selector that needs them is a Workflow field's.

## Workflow entity fields

A Workflow's `spec.fields` adds to the engine's form fields; an `entity` field takes catalog entities. The form draws it as `<kigumi-picker source="workflows/field">` with the Workflow and the field as parameters, which suggests what the catalog selects for the user. `multiple` takes several, comma-separated, up to `maxItems` (1 to 50, 10 when left out). The engine checks every value again when the run starts. The field must be text in the engine; workflows and the engines say more.

<!-- test: sdk/go/workflowfields -->
```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: promote-service
spec:
  owner: platform
  engine: workflow-dagu
  workflow: promote-service
  fields:
    ENVIRONMENT:                     # one production or staging environment
      entity: {kinds: [environment], tiers: [production, staging]}
    SERVICE:                         # services of the user's teams, with no errors
      entity:
        kinds: [component]
        types: [service]
        owners: [my-groups]
        problems: no-errors
    NOTIFY:                          # people and teams, up to 5
      entity:
        kinds: [user, group]
        not: [{types: [bot]}]
      multiple: true
      maxItems: 5
```

### Mistakes show on the Workflow

A Workflow whose `spec.fields`, `spec.targets` or `spec.prefill` the form cannot use is still loaded; the workflows plugin answers [`entity-validator.v1`](../workflows/README.md#checks) for it, so each mistake shows with the Workflow in the catalog, at its field, such as `spec.fields.TEAM.where.owners`, and fails `kigumi catalog validate --server` before the change merges. A `requires` that names no declared permission is a warning, since the field then offers every entity as disabled. A `where` that reads the entity the run is for in a Workflow without `spec.targets` is an error, as the field then takes nothing. The catalog itself warns of a kind a selector names that it does not load, and the engine of a `{values.X}` naming a field its form does not have (workflow-dagu: a DAG param), so every name a selector or template holds is checked before it merges.

## Workflow picker fields

A `picker` field takes the values of any picker, instead of entities: cloud regions, machine sizes, repositories. Name a [named picker](#named-pickers), or a picker by `source` with its parameters. A parameter is a template of the entity the run is for, so the field can offer what fits it.

<!-- test: sdk/go/workflowfields pickers -->
```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: add-cache
spec:
  owner: platform
  engine: workflow-dagu
  workflow: add-cache
  targets:
    - {kinds: [component]}
  fields:
    REGION:                          # kigumi.yml's region, up to 3
      picker: {name: region}
      multiple: true
      maxItems: 3
    SIZE:                            # the sizes for the component's lifecycle
      picker:
        source: picker-static/sizes
        params: {lifecycle: "{spec.lifecycle}"}
        depends: [REGION]            # REGION's value goes to the picker too
```

- The form draws the field as `<kigumi-picker>` with a `<kigumi-picker-source>` of its picker, the parameters filled in from the entity. `depends` sends the named fields' values as `values`, as for [fields that depend on others](#fields-that-depend-on-others).
- When the run starts, and when it's retried or run again, the engine asks the picker to name each value (`lookup`), as the user. A value it answers missing or disabled refuses the run. So does a picker that can't answer, or has no `lookup`: a value is never taken unchecked.
- When the entity has nothing for a parameter's template, or the run is for no entity, the field takes nothing, and the form says why.
- A named picker takes its parameters from kigumi.yml, never from the Workflow. A parameter can't be `q`, `limit`, `cursor`, `value` or `values` (the caller's), or an attribute of `<kigumi-picker-source>` such as `label`, `data-*` or `aria-*`.
- `entity`, `requires`, `discover` and `where` are for entity fields only. The engine's param must be text.
- The workflows plugin checks the Workflow: a picker that isn't there, or a parameter its listing doesn't declare, shows as a problem at the field.

## Only what the user may use

A selector says which entities a field takes; it cannot say which of them this user may use. Reading is not using: everyone may read the Environments, and developers may still not restart a service in production. A field's `requires` names a permission the user must hold on each entity they pick, checked as them with the entity as the resource (its ref, in full) and the context `workflow`, the Workflow in full, `field`, the field's name, and `target`, the entity the run is for in full, left out when there is none. A policy decides, such as permission-rbac's; the permission is `workflows.field.use`, declared by the workflows plugin.

<!-- test: sdk/go/workflowfields requires -->
```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: restart-service
spec:
  owner: platform
  engine: workflow-dagu
  workflow: restart-service
  fields:
    ENVIRONMENT:                     # any environment the user may read, but only those they may use
      entity: {kinds: [environment]}
      requires: workflows.field.use
    NOTIFY:                          # no requires: whatever they may read
      entity: {kinds: [user, group]}
      multiple: true
```

The picker shows it. For a field with `requires`, the `workflows/field` picker asks `permission.v1` once for each page of rows, as the user, with the question the engine asks of a value (`Field.Check` of `sdk/go/workflowfields`), and sets `disabled` on each row they may not use. The row is still listed, so they see it exists, and cannot be picked; `lookup` says the same of a value the form kept. The text is the same everywhere and never says why: "You don't have permission to use this here". If `permission.v1` cannot answer, every row is disabled, "Permissions can't be checked right now", and the picker still answers: nothing is offered that was not checked. A provider that does the same uses `picker.Reasons`, which gives each row its text.

The catalog's `entity` picker takes the same idea for any field, as the parameter `requires`, a permission name. Each suggestion is checked as the user with the entity as the resource, in full, and no context:

<!-- test: ui-shell -->
```html
<kigumi-picker source="catalog/entity" kind="environment" tier="development,staging" requires="workflows.field.use">
  <input name="environment">
</kigumi-picker>
```

Only the engine's check is the check. A picker only shows what the user may do; the engine asks again when the run starts, and when it is retried or run again, and refuses a value they may not use, saying `you may not use <ref> for this field` and no more. A check it cannot get answered refuses the run: it fails closed, as every permission check does. Where nobody provides `permission.v1`, permissions are off, and nothing is disabled or refused.

## Entities the user may only find

In a closed catalog a user may find entities they may not read (`catalog.entity.discover`): the catalog's list shows them as Limited rows, with their name, title and owner. A field that only names an entity, such as an owner, can offer them too, with the `entity` picker's `discover="true"`, as a Workflow field's `discover: true` does:

<!-- test: ui-shell -->
```html
<kigumi-picker source="catalog/entity" kind="group" discover="true"><input name="owner"></kigumi-picker>
```

Such a row is what the Limited row shows, marked `limited`, and the element tags it "Limited"; it is found only as the list finds it, by `kind`, `namespace`, `name` and `owner` and what is typed in its name or title, so a field narrowed by anything else offers only what the user may read. Use it only where the server that takes the value accepts a ref the user may only find. A page never sets it on a Workflow's entity field: `workflows/field` takes no `discover`. The Workflow's author does, with the field's `discover` (see [workflows](../workflows/README.md#entities-the-user-may-only-find)), and the engine then takes such a value through the same question. `discover="true"` with `requires` is refused, as is a field with both.

## Fields that depend on others

A field may take only what fits what the form has in another field, or the entity the run is for: services of the team just chosen, environments in the target's system. Its `where` is an entity selector, beside `entity`, whose strings are [templates](expressions.md#templates), filled in for each run. `{values.TEAM}` is what the form has in TEAM (for an entity field, its refs), and the entity fields of the target are the ones `prefill` has: `{name}`, `{namespace}`, `{spec.system}`, `{labels.env}`. The field takes an entity when `entity` and the filled `where` both select it, so `where` may have `types`, `lifecycles`, `namespaces`, `names`, `tags`, `labels`, `annotations`, `owners`, `systems`, `environments`, `within` (`within: ["{values.DOMAIN}"]`: what is inside the domain chosen), `relations` and `fields`, but not `kinds`, `tiers`, `problems`, `groupDepth`, `not` or `filter`, and none that `entity` has too (`relations` add to its own), so the two never contradict each other.

<!-- test: sdk/go/workflowfields where -->
```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: restart-team-service
spec:
  owner: platform
  engine: workflow-dagu
  workflow: restart-team-service
  targets:
    - {kinds: [system]}
  fields:
    TEAM:                            # any group
      entity: {kinds: [group]}
    SERVICE:                         # a service of that team, in the system the run is for
      entity: {kinds: [component], types: [service]}
      where:
        owners: ["{values.TEAM}"]
        systems: ["{name}"]
    ENVIRONMENT:                     # the Environment that service runs in, read from it
      entity: {kinds: [environment]}
      where:
        namespaces: ["{entities.SERVICE.spec.environment|namespace}"]
        names: ["{entities.SERVICE.spec.environment|name}"]
```

`{entities.SERVICE.spec.environment}` reads the entity SERVICE holds, one hop: any field a template takes of an entity (`name`, `spec.<path>`, `labels.<key>` ...), read from the catalog as the user sees it, so what the closed catalog keeps from them is no value. SERVICE must be an entity field of the same Workflow that takes one entity and does not `discover` (a found entity shows no fields); anything else is refused when the Workflow is read. The field depends on SERVICE as on a `{values.SERVICE}`, and while the entity there lacks the field it offers nothing, saying so ("What you chose in SERVICE has no spec.environment"); the engine refuses a value then, "the entity in SERVICE has no spec.environment". The picker reads SERVICE's entity for each request and the engine again when the run starts, both as the user, through `Field.ReadEntities` and `Resolve`. It is one hop only: `entities.SERVICE` never reads further, into the entities SERVICE's own fields name.

While a template cannot be filled in, because TEAM is empty or the run has no entity, the field takes nothing: the `workflows/field` picker offers no rows and answers `waiting: ["TEAM"]`, which the form shows in the list as "Choose Team first", by the label it gives TEAM, and a `notice` saying the same for a caller that draws no form; the engine refuses a value for it, "depends on TEAM, which is empty". A list item that is only one placeholder, such as `"{values.TEAM}"`, makes one item of each ref when the field is `multiple`. Fields that depend on each other in a circle, itself included, are refused when the Workflow is read, and the engine resolves the others in the order they need.

The form gives the picker the names of what it depends on, in `depends`, and the picker sends each one's value with every request, as `values=NAME=value`:

<!-- test: ui-shell -->
```html
<form>
  <kigumi-picker source="workflows/field" workflow="workflow:default/restart-team-service" field="TEAM"><input name="TEAM"></kigumi-picker>
  <kigumi-picker source="workflows/field" workflow="workflow:default/restart-team-service" field="SERVICE" depends="TEAM"><input name="SERVICE"></kigumi-picker>
</form>
```

When TEAM changes, the picker asks again about what SERVICE holds and removes what is no longer offered ("Removed Payments API: no longer offered"), as `lookup` with the new values says it missing or not allowed. The selector is the one place that is filled in: the picker, its lookup and the engine all call `Field.Selector` of `sdk/go/workflowfields`, so a value is taken exactly when the form offered it. Your own picker.v1 provider can do the same: answer no rows with `waiting`, the names of the `values=NAME=value` parameters it needs first, which `<kigumi-picker depends>` sends, and `notice`, a sentence of at most 256 characters for a caller that cannot say it in its own words.

<!-- test: sdk/go/picker notice -->
```json
{"items": [], "waiting": ["TEAM"], "notice": "Choose TEAM first"}
```

## Anything else: filter

When no field of the selector says it, an entity selector's `filter` does: a [CEL](expressions.md#selector-filters) expression, true of the entities it selects, over `entity` and `user`. It is for a Workflow's field, a layout's `match` and a `queryEntities` body, never for a query string, so `<kigumi-picker>` has no attribute for it.

<!-- test: sdk/go/workflowfields filter -->
```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: deploy-service
spec:
  owner: platform
  engine: workflow-dagu
  workflow: deploy-service
  fields:
    SERVICE:                         # a service that depends on something, as the user sees it
      entity:
        kinds: [component]
        filter: "entity.spec.type == 'service' && entity.relations.exists(r, r.type == 'dependsOn')"
```

The catalog applies it for the user, to the entity as they may see it: a field or a relation a closed catalog hides from them is not there to filter on. An expression that errors for an entity, such as reading a field it does not have, leaves that entity out and the rest are still offered; one that does not compile is a problem with the Workflow, found when it is read. The engine checks a value again by asking the catalog the same, so a value is taken exactly when the picker offered it.

## Writing a provider

A provider is a plugin that provides `picker.v1` and serves its three operations under `/_kigumi/cap/picker.v1`, for core to call with the plugin's own bearer token and, for a user, their `X-Kigumi-Identity`. The plugin protocol itself, its manifest, token and health, is in kigumi's `docs/plugin-development.md`.

| Operation | What it answers |
|---|---|
| `GET /pickers` | The pickers it has: `id`, `label`, and the `params` that narrow each one (`multiple` for one that takes comma-separated values). |
| `GET /pickers/{id}?q=&limit=&cursor=` | At most `limit` suggestions (10 by default, at most 50) matching `q`, best first, as `{items: [...], nextCursor?}`. An empty `q` asks for the first suggestions. With more matches, answer a `nextCursor` of your own, which the caller sends back as `cursor` with the same `q` and parameters. |
| `GET /pickers/{id}/values?value=...` | Optional. For each of 1 to 50 values, in order, what suggest would show for it, or `{value, missing: true}`. Without it (`404`) callers show raw values. |

A suggestion has a `value` (what the field takes) and a `label`, and may have a `description`, a `group` to list it under, `badges` (a `label` and a `tone`, always text), `detail` rows for the preview, an `href`, a `disabled` reason (it is still listed, so the user sees why it cannot be picked), a `problems` count `limited` (the user may only find it, not read it, so the row has only what finding shows; the element says "Limited") and `starred` (the user starred it; list those first). The contract has the limits.

<!-- test: sdk/go/picker suggest -->
```json
{
  "items": [
    {
      "value": "aws/eu-west-1",
      "label": "Europe (Ireland)",
      "description": "aws/eu-west-1",
      "group": "AWS",
      "badges": [{"label": "default", "tone": "info"}],
      "detail": [{"label": "Country", "value": "Ireland"}],
      "href": "https://aws.amazon.com/about-aws/global-infrastructure/regions_az/"
    },
    {"value": "aws/eu-north-1", "label": "Europe (Stockholm)", "disabled": "not enabled for this account"}
  ],
  "nextCursor": "2"
}
```

Lookup answers each value as suggest would show it. A value that does not exist and one the user may not see are answered alike, as missing, so that an answer never tells a user that something they cannot see exists.

<!-- test: sdk/go/picker lookup -->
```json
{"items": [{"value": "aws/eu-west-1", "label": "Europe (Ireland)"}, {"value": "aws/mars-1", "missing": true}]}
```

Errors are `{"error": {"code", "message"}}`: `401` without a user, `404 picker_not_found` for a picker that is not there (or, for one shaped by data such as a Workflow's, that the user may not see), `400 bad_param` for a parameter the picker does not declare or a bad value, and `503` when it cannot answer.

<!-- test: sdk/go/picker error -->
```json
{"error": {"code": "bad_param", "message": "limit must be an integer from 1 to 50"}}
```

### In Go

[`sdk/go/picker`](../sdk/README.md#picker) has the types of the answers, the limits, the reading of requests and the answers for errors, each tied by a test to the contract. This is a whole provider of a fixed list, which also runs as the package's example: it ranks what starts with the typed text before what only has it inside, pages with a cursor of its own, narrows by a `cloud` parameter and answers `missing` for a value it does not have.

<!-- test: sdk/go/picker example_test.go -->
```go
package picker_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/picker"
)

type region struct{ cloud, id, name, country string }

var regions = []region{
	{"aws", "eu-west-1", "Europe (Ireland)", "Ireland"},
	{"aws", "eu-central-1", "Europe (Frankfurt)", "Germany"},
	{"aws", "us-east-1", "US East (N. Virginia)", "United States"},
	{"gcp", "europe-west1", "Belgium", "Belgium"},
	{"gcp", "us-east1", "South Carolina", "United States"},
}

func (r region) suggestion() picker.Suggestion {
	return picker.Suggestion{
		Value:       r.cloud + "/" + r.id,
		Label:       r.name,
		Description: r.cloud + "/" + r.id,
		Group:       strings.ToUpper(r.cloud),
		Detail:      []picker.Detail{{Label: "Country", Value: r.country}},
	}
}

// rank is how well r matches what the user typed: 0 when its name or its
// id starts with it, 1 when it is anywhere in them, -1 when it is not.
func (r region) rank(q string) int {
	name := strings.ToLower(r.name)
	switch {
	case strings.HasPrefix(name, q) || strings.HasPrefix(r.id, q):
		return 0
	case strings.Contains(name+" "+r.cloud+"/"+r.id, q):
		return 1
	}
	return -1
}

func regionsProvider() http.Handler {
	mux := http.NewServeMux()
	const base = "/_kigumi/cap/picker.v1/pickers"

	mux.HandleFunc("GET "+base, func(w http.ResponseWriter, r *http.Request) {
		picker.WriteJSON(w, http.StatusOK, picker.Listing{Items: []picker.Picker{{
			ID: "regions", Label: "Cloud region",
			Params: []picker.Param{{Name: "cloud", Description: "aws or gcp", Multiple: true}},
		}}})
	})

	// which reads the parameters a call has besides its own, and the cloud
	// they narrow it to; none means every cloud.
	which := func(w http.ResponseWriter, params map[string][]string) ([]string, bool) {
		for name := range params {
			if name != "cloud" {
				picker.WriteError(w, http.StatusBadRequest, "bad_param", "the picker takes no parameter "+strconv.Quote(name))
				return nil, false
			}
		}
		var clouds []string
		for _, v := range params["cloud"] {
			clouds = append(clouds, strings.Split(v, ",")...)
		}
		return clouds, true
	}

	mux.HandleFunc("GET "+base+"/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "regions" {
			picker.WriteError(w, http.StatusNotFound, "picker_not_found", "no such picker")
			return
		}
		if _, ok := picker.RequireIdentity(w, r); !ok {
			return
		}
		req, err := picker.ParseSuggest(r)
		if err != nil {
			picker.Reject(w, err)
			return
		}
		clouds, ok := which(w, req.Params)
		if !ok {
			return
		}
		// The cursor is how many matches the earlier pages took.
		skip, _ := strconv.Atoi(req.Cursor)
		var matches []region
		for rank := 0; rank <= 1; rank++ {
			for _, g := range regions {
				if g.rank(strings.ToLower(req.Q)) == rank && (clouds == nil || slices.Contains(clouds, g.cloud)) {
					matches = append(matches, g)
				}
			}
		}
		page := picker.SuggestPage{}
		for _, g := range matches[min(skip, len(matches)):min(skip+req.Limit, len(matches))] {
			page.Items = append(page.Items, g.suggestion())
		}
		if skip+req.Limit < len(matches) {
			page.NextCursor = strconv.Itoa(skip + req.Limit)
		}
		picker.WriteAnswer(w, page)
	})

	mux.HandleFunc("GET "+base+"/{id}/values", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "regions" {
			picker.WriteError(w, http.StatusNotFound, "picker_not_found", "no such picker")
			return
		}
		if _, ok := picker.RequireIdentity(w, r); !ok {
			return
		}
		req, err := picker.ParseLookup(r)
		if err != nil {
			picker.Reject(w, err)
			return
		}
		page := picker.LookupPage{}
		for _, v := range req.Values {
			item := picker.Missing(v)
			for _, g := range regions {
				if g.cloud+"/"+g.id == v {
					item = picker.Found(g.suggestion())
				}
			}
			page.Items = append(page.Items, item)
		}
		picker.WriteAnswer(w, page)
	})
	return mux
}

func get(h http.Handler, path string) {
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set(picker.IdentityHeader, "a user's token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	fmt.Print(rec.Code, " ", rec.Body.String())
}

func Example() {
	h := regionsProvider()
	const base = "/_kigumi/cap/picker.v1/pickers/regions"

	// What starts with the typed text comes before what only has it inside.
	get(h, base+"?q=e&limit=2")
	get(h, base+"?q=e&limit=2&cursor=2")
	// A value that is there is named; one that is not is missing.
	get(h, base+"/values?value=gcp/us-east1&value=aws/mars-1")
	// A parameter the picker does not have is the caller's mistake.
	get(h, base+"?region=eu")

	// Output:
	// 200 {"items":[{"value":"aws/eu-west-1","label":"Europe (Ireland)","description":"aws/eu-west-1","group":"AWS","detail":[{"label":"Country","value":"Ireland"}]},{"value":"aws/eu-central-1","label":"Europe (Frankfurt)","description":"aws/eu-central-1","group":"AWS","detail":[{"label":"Country","value":"Germany"}]}],"nextCursor":"2"}
	// 200 {"items":[{"value":"gcp/europe-west1","label":"Belgium","description":"gcp/europe-west1","group":"GCP","detail":[{"label":"Country","value":"Belgium"}]},{"value":"aws/us-east-1","label":"US East (N. Virginia)","description":"aws/us-east-1","group":"AWS","detail":[{"label":"Country","value":"United States"}]}],"nextCursor":"4"}
	// 200 {"items":[{"value":"gcp/us-east1","label":"South Carolina","description":"gcp/us-east1","group":"GCP","detail":[{"label":"Country","value":"United States"}]},{"value":"aws/mars-1","missing":true}]}
	// 400 {"error":{"code":"bad_param","message":"the picker takes no parameter \"region\""}}
}
```

The same package says who the call is for: `picker.RequireIdentity` answers `401` without a user, and a provider that suggests different things to different users verifies the token with [`sdk/go/identity`](../sdk/README.md#identity) and asks its own sources as that user.

### In another language

Nothing needs the SDK: the contract is plain HTTP. This provider of the same list is Node's own `http` module, with no packages. A test runs it and checks its answers against the contract.

<!-- test: sdk/go/picker node -->
```js
// A picker.v1 provider of cloud regions. It leaves out the plugin protocol's
// manifest, health and bearer token, which a real plugin serves.
const http = require("node:http");

const regions = [
  { value: "aws/eu-west-1", label: "Europe (Ireland)", cloud: "aws", country: "Ireland" },
  { value: "aws/eu-central-1", label: "Europe (Frankfurt)", cloud: "aws", country: "Germany" },
  { value: "aws/us-east-1", label: "US East (N. Virginia)", cloud: "aws", country: "United States" },
  { value: "gcp/europe-west1", label: "Belgium", cloud: "gcp", country: "Belgium" },
  { value: "gcp/us-east1", label: "South Carolina", cloud: "gcp", country: "United States" },
];

const send = (res, status, body) => {
  res.writeHead(status, { "content-type": "application/json", "cache-control": "no-store" });
  res.end(JSON.stringify(body));
};
const fail = (res, status, code, message) => send(res, status, { error: { code, message } });

const suggestion = (r) => ({
  value: r.value,
  label: r.label,
  description: r.value,
  group: r.cloud.toUpperCase(),
  detail: [{ label: "Country", value: r.country }],
});

// rank is 0 when the label or the value starts with what was typed, 1 when it
// is anywhere in them, and -1 when it is not.
const rank = (r, q) => {
  const label = r.label.toLowerCase();
  const id = r.value.split("/")[1];
  if (label.startsWith(q) || id.startsWith(q)) return 0;
  return (label + " " + r.value).includes(q) ? 1 : -1;
};

http
  .createServer((req, res) => {
    const url = new URL(req.url, "http://localhost");
    const m = url.pathname.match(/^\/_kigumi\/cap\/picker\.v1\/pickers(?:\/([^/]+)(\/values)?)?$/);
    if (req.method !== "GET" || !m) return fail(res, 404, "not_found", "no such endpoint");
    const [, id, values] = m;
    if (!id) return send(res, 200, { items: [{ id: "regions", label: "Cloud region", params: [] }] });
    if (id !== "regions") return fail(res, 404, "picker_not_found", "no such picker");
    // Calls are made for a user: the provider suggests what they may see.
    if (!req.headers["x-kigumi-identity"]) return fail(res, 401, "unauthenticated", "picker calls are made for a user");

    if (values) {
      const asked = url.searchParams.getAll("value");
      if (asked.length < 1 || asked.length > 50 || asked.some((v) => v === "" || v.length > 512)) {
        return fail(res, 400, "bad_param", "give from 1 to 50 values, each up to 512 characters");
      }
      return send(res, 200, {
        items: asked.map((v) => {
          const r = regions.find((r) => r.value === v);
          return r ? suggestion(r) : { value: v, missing: true };
        }),
      });
    }

    // The picker has no parameters, and no paging: it answers a page of
    // limit matches and no nextCursor.
    for (const name of url.searchParams.keys()) {
      if (!["q", "limit", "cursor"].includes(name)) return fail(res, 400, "bad_param", `the picker takes no parameter "${name}"`);
    }
    const q = (url.searchParams.get("q") ?? "").toLowerCase();
    const limit = Number(url.searchParams.get("limit") ?? 10);
    if (q.length > 256 || !Number.isInteger(limit) || limit < 1 || limit > 50) {
      return fail(res, 400, "bad_param", "q is up to 256 characters and limit from 1 to 50");
    }
    const items = regions
      .map((r) => [r, rank(r, q)])
      .filter(([, score]) => score >= 0)
      .sort((a, b) => a[1] - b[1])
      .slice(0, limit)
      .map(([r]) => suggestion(r));
    send(res, 200, { items });
  })
  .listen(Number(process.env.PORT ?? 8080));
```

### The manifest

The plugin says it provides `picker.v1` in its manifest, and a Go plugin prints it with `--manifest`.

<!-- test: sdk/go/picker manifest -->
```yaml
apiVersion: kigumi/v1
name: regions
version: 0.1.0
description: Cloud regions, for forms that take one
provides: [picker.v1]
```

Core lists a many-provider capability's providers, so nothing else is needed: pages use the picker as `source="regions/regions"` (the plugin's name, then the picker's `id`). Renaming the plugin in `kigumi.yml` changes the source.

## Named pickers

A named picker is a role that `kigumi.yml` maps to a picker and its parameters, so many pages ask for `name="user"` and the operator decides what answers. `GET /_kigumi/pickers` lists them for pages. Unless `pickers` sets them, `user`, `group` and `serviceaccount` are the catalog's `entity` picker with `kind: User`, `kind: Group` and `kind: ServiceAccount`. The key is a name of up to 63 lowercase letters, digits and hyphens, and each `params` value is a string or a list of strings, any of which may match (core sends a list comma-separated, so an item has no comma).

<!-- test: sdk/go/picker config -->
```yaml
pickers:
  user:
    source: catalog/entity
    params:
      kind: [User]
  region:
    source: regions/regions
    params:
      cloud: [aws]
```

A page asks `<kigumi-picker name="region">`, and gives it no parameters: the name may point at another plugin, whose parameters differ. Core checks each named picker against the plugin's listing when the plugin answers, and leaves one out, with a warning, that names an unknown picker or a parameter its listing does not declare, so declare every parameter, and `multiple` for one that takes several values. Use a name for a role many pages share, and `source` for a field of its own.

## In sandboxed extensions

An extension of the catalog's entity pages runs in a sandboxed frame, with no origin of its own. `<kigumi-picker>` works there by the extension's mode. In `kit` mode the page draws the element, which makes its calls as the user, and the extension sees only the input's `input` and `change` events and its value, never the suggestions. In `frame` mode, and in a dialog the extension opens, the picker runs in the frame, and the page relays its `picker.v1` GETs and the list of named pickers as the user, and keeps its recents; the extension sees the events too. The frame can ask for nothing else of the page. [Entity pages](../catalog/docs/entity-pages.md) has the modes.

## Who checks what

- The catalog applies a selector as the user it asks for: it reads only what they may read, and `me` and `my-groups` are theirs. A provider enforces its own access the same way, whatever the picker was asked.
- `lookup` answers `missing` alike for a value that does not exist and one the user may not see, so it never tells a user that something they cannot see exists.
- A Workflow's picker field is checked the same way: the engine asks the field's picker to name each value as the user (`workflowfields.ResolvePickers`), when the run starts and when it's retried or run again. Missing, disabled or no answer refuses the run.
- A picker only suggests. Whoever takes the value checks it again as the user: an engine resolves a Workflow's entity fields when the run starts (`workflowfields.Resolve`, and `Find` for one value), asking the catalog about each with the field's selector narrowed to that entity, so a value is taken exactly when the picker offered it, and one the user may not read or the selector does not select refuses the run.
- `requires` is checked twice, with one question: the picker marks a row it lists `disabled` for the user (`Field.Check` of `sdk/go/workflowfields` builds the question for the workflows picker and the engine alike), and the engine asks again for each value as the user, before the run starts and when it is retried or run again, which is the check that holds. Neither says why a value was denied.
- `discover="true"` offers an entity the user may only find exactly as the catalog's list finds and shows it, never more. The server that takes such a ref checks it as it checks any other; a field with `requires`, which needs the entity in full, never offers it, and a Workflow's field only when its author says `discover`.
- A frame gets from the page only `picker.v1` GETs, and the named pickers list, made as the user.
- Nothing is filtered in the browser that the server has not: a page's own filtering of suggestions is for looks, never for trust.
