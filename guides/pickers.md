# Pickers

A picker suggests values for a form field as people type. It offers only what the person can see.

| You want to | Read |
|---|---|
| Put a picker on a page | This page |
| Use one in a Workflow's form | [Workflow fields](workflow-fields.md) |
| Suggest your own things, such as repositories | [Write a picker](writing-pickers.md) |
| Offer a fixed list from kigumi.yml | [picker-static](../picker-static/README.md) |

**A picker only suggests. The server that takes the value must check it again,** as the user, because a browser can send anything.

## Put one on a page

Wrap an input. The [shell](../ui-shell/docs/plugin-pages.md) loads the element for you:

<!-- test: ui-shell -->
```html
<kigumi-picker name="user"><input name="approver" placeholder="Find a user"></kigumi-picker>
<kigumi-picker source="catalog/entity" kind="Component" owner="my-groups" type="service,website"><input name="service"></kigumi-picker>
```

Choose the picker in one of two ways, not both:

- **`name`** is a [named picker](#named-pickers), such as `user`. The operator decides what answers. Use it for a role that many pages share. It takes no parameters.
- **`source`** is one picker, as `<plugin>/<id>`. Use it for a field of its own. The other attributes are the picker's parameters.

With an unknown picker, or one the user can't open, the field is a plain text field. When kigumi checks plugin access, people also need access to the plugin that answers.

### The value

The input holds the value, so a form, a `FormData` and `input.value` read one string.

- **One value:** people can also type it. While the box doesn't have the focus, it shows the value's name, such as `Bob` for `user:default/bob`.
- **`multiple`:** the values are separated by commas, such as `user:default/ana,user:default/bo`. The input becomes `type="hidden"`, and a text box takes its place, with the input's `id`, `aria-label`, `placeholder` and classes. A value never holds a comma. In a script, `element.value` reads and sets the same string.

Start with values by giving `value`, on the element or on the input:

<!-- test: ui-shell -->
```html
<kigumi-picker source="catalog/entity" kind="environment" value="environment:default/prod"><input name="environment"></kigumi-picker>
<kigumi-picker name="group" multiple max="3" min="1" allow-custom value="group:default/payments,group:default/platform"><input name="teams"></kigumi-picker>
```

The picker looks up the names of values it is given:

| The value | How it shows |
|---|---|
| Exists, and the picker offers it | Its name. |
| Exists, but the picker doesn't offer it here | Its name, marked "Not offered here". |
| Exists, but the user may not use it | Its name, marked as not allowed, with the reason when they point at it. |
| Doesn't exist, or the user can't see it | Marked as missing. |
| The picker has no `lookup` | The value as it is. |

It stays in the field, and is sent, until the user removes it. Your server decides what to do with it.

### Attributes

<!-- attributes: a test in ui-shell keeps this table to the element's ATTRS -->
| Attribute | Meaning |
|---|---|
| `name` | A named picker. |
| `source` | A picker as `<plugin>/<id>`. |
| `multiple` | Choose several. They show as chips. |
| `max` | Most values with `multiple`: 10 by default, at most 50. |
| `min` | Fewest values with `multiple`. The form doesn't submit with fewer. |
| `required` | At least one value. |
| `placeholder` | The box's hint, while nothing is chosen. |
| `value` | The value to start with, separated by commas with `multiple`. |
| `allow-custom` | With `multiple`, also take text that isn't a suggestion, on `Enter`, `,` or leaving the box. With one value, that is always so. |
| `disabled` | Takes no input, and the values aren't sent. |
| `readonly` | Shows the values, which can't be changed. |
| `limit` | Suggestions on a page: 8 by default, at most 50. |
| `depends` | Other fields of the form that [narrow what it offers](#depend-on-other-fields). |
<!-- /attributes -->

Any other attribute is a parameter of the picker, except `data-*`, `aria-*` and global ones such as `class` and `id`. Give several values with commas.

HTML makes attribute names lowercase, so parameter names are lowercase too, such as `group-depth`.

### Events

`input` and `change` fire on the input, as if someone typed. Two more fire on the element, when the user picks or removes a value:

<!-- test: ui-shell -->
```js
const picker = document.querySelector("kigumi-picker[name=group]");
picker.addEventListener("kigumi:pick", (e) => console.log("picked", e.detail.value, e.detail.label));
picker.addEventListener("kigumi:remove", (e) => console.log("removed", e.detail.value));
picker.querySelector("input").addEventListener("change", (e) => console.log("now", e.target.value.split(",")));
```

- `kigumi:pick` has `{value, label, description?}`, and `kigumi:remove` has `{value}`. Neither fires for a value the page sets.
- The `input` event of a pick has `detail.kigumiPick: true`.

## Choose catalog entities

The catalog provides the picker `catalog/entity`. It suggests every entity the user can read. Narrow it with an [entity selector](../../kigumi/docs/catalog-entities/selectors.md), written as attributes:

<!-- test: ui-shell -->
```html
<kigumi-picker source="catalog/entity" kind="component" tier="production" owner="my-groups"><input name="component"></kigumi-picker>
```

An attribute takes several values with commas, and any can match. All attributes must hold. `me` and `my-groups` are the signed-in user and their groups. They come from the user's verified identity, never from a parameter, and match nothing when there is no user. `my-groups` is the groups the user is directly in. `groupDepth` adds the parents of those.

### The entity selector

Workflow fields use the same selectors, written as YAML. These examples are for the user alice, who is in the groups `payments` and `platform`:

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

Some selectors don't fit in attributes:

- `label`, `annotation` and `field` (`key=pattern`) and `relation` (`type:target`) take only one value.
- `not` and `filter` have no attribute. Use a [Workflow field](workflow-fields.md) for those.

The table is tested against this small catalog. An entity has the tier of its environment.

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

### Only what the user may use

People can often read an entity that they can't use, such as the production environment. With `requires`, the picker checks a permission for each suggestion:

<!-- test: ui-shell -->
```html
<kigumi-picker source="catalog/entity" kind="environment" tier="development,staging" requires="workflows.field.use">
  <input name="environment">
</kigumi-picker>
```

An entity they can't use is still listed, but can't be picked. It shows "You don't have permission to use this here", and never why. If permissions can't be checked, every row shows "Permissions can't be checked right now".

- **The check is about the entity alone,** without any context.
- **Your server must make it again.**
- **Without a permission plugin,** permissions are off, and every row can be picked.

### Entities the user may only find

In a closed catalog, people can find some entities without reading them (`catalog.entity.discover`). To offer those too, such as for an owner, set `discover`:

<!-- test: ui-shell -->
```html
<kigumi-picker source="catalog/entity" kind="group" discover="true"><input name="owner"></kigumi-picker>
```

They are tagged "Limited", and show only what the catalog's list shows of them.

- **They are found only** by `kind`, `namespace`, `name`, `owner` and the text typed. A picker narrowed by anything else offers only what the user can read.
- **Your server must accept them:** use this only where it takes a ref the user can't read.
- **Not with `requires`.** The picker refuses both together.
- **Not on `workflows/field`.** There, the Workflow's author sets the field's `discover`.

## Depend on other fields

Name other fields of the form in `depends`. The picker sends their values with every request:

<!-- test: ui-shell -->
```html
<form>
  <kigumi-picker source="workflows/field" workflow="workflow:default/restart-team-service" field="TEAM"><input name="TEAM"></kigumi-picker>
  <kigumi-picker source="workflows/field" workflow="workflow:default/restart-team-service" field="SERVICE" depends="TEAM"><input name="SERVICE"></kigumi-picker>
</form>
```

- **The picker must support it,** with a parameter called `values`. Others refuse the request. `workflows/field` has it.
- **The values go** as `values=NAME=value`, repeated, and `values=NAME=` for an empty or missing field. Names are separated by spaces, and looked up in the same form, or in the page when there is no form.
- **When a field changes,** the picker asks again about what is chosen. It removes what is no longer offered, and says so: "Removed Payments API: no longer offered". `input`, `change` and `kigumi:remove` fire.
- **While a value is missing,** the list shows what to do first, such as "Choose Team first".

## Several sources in one field

To offer values from several pickers in one box, put a `<kigumi-picker-source>` for each inside the picker. The picker itself then has no `name` or `source`:

<!-- test: ui-shell -->
```html
<kigumi-picker multiple max="5">
  <kigumi-picker-source source="catalog/entity" kind="component" label="Components"></kigumi-picker-source>
  <kigumi-picker-source source="catalog/entity" kind="resource" owner="my-groups" label="My resources"></kigumi-picker-source>
  <kigumi-picker-source name="group"></kigumi-picker-source>
  <input name="targets">
</kigumi-picker>
```

A source has `name` or `source`, and its parameters. `label` is the heading for its rows when they have no `group` of their own.

- **Order:** the rows come in the order you write the sources. Each source ranks its own.
- **Use sources whose values can't clash,** such as different kinds. The form can't tell which source a value came from. When two sources have the same value, the first one written that finds it gives the name.
- **A source that fails,** or takes over 5 seconds, shows "Components is unavailable" in its place. The others still work.
- **"Load more"** asks every source that has more.
- **The sources are read once,** when the element is added to the page. Later changes to them do nothing.
- **If the picker also has a `name` or `source`,** the sources inside win, and the console warns.

## Named pickers

A named picker is a role, such as `user`, that kigumi.yml maps to a picker:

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

Pages then use `<kigumi-picker name="region">`, and the operator can change what answers.

- **There already:** `user`, `group` and `serviceaccount`. They are the catalog's `entity` picker with a `kind`, unless you set them.
- **Names** have up to 63 lowercase letters, digits and hyphens.
- **`params`** are strings or lists of strings. Any value of a list can match. No value can have a comma in it.
- **Core checks them** when the plugin answers. It leaves out a picker the plugin doesn't have, or one with a parameter it doesn't declare, and logs a warning.

`GET /_kigumi/pickers` lists them.

## What people see

When the box gets the focus, the list opens with, in this order:

1. **Starred:** the user's [starred entities](../catalog/README.md#starred-entities), or whatever the picker marks as starred.
2. **Recent:** what the user picked before from this picker with these parameters, at most 8. The browser keeps the values for each user. One they can no longer pick is left out. There are none when the user isn't known or the browser blocks storage.
3. **The picker's own suggestions,** under their groups.

Each value is listed once. The marked row shows a card with its details and a link. Show the same card for a ref anywhere on a page with [`<kigumi-entity-ref>`](../ui-shell/docs/plugin-pages.md#kigumi-entity-ref):

<!-- test: ui-shell -->
```html
<kigumi-entity-ref ref="component:default/payments"><a href="/catalog/component/default/payments">payments</a></kigumi-entity-ref>
```

When nothing it suggests is what was typed, a picker can offer a "Create new..." link, which opens a new tab. The catalog's picker has one when `pickerCreateHref` is set.

| Key | What it does |
|---|---|
| `↑` `↓` | Mark a suggestion. |
| `Enter` | Picks it, without submitting the form. |
| `Escape` | Closes the list. |
| `Tab` | Reaches the "Create new..." link. |
| `Backspace` | In an empty box with `multiple`: removes the last value. |
| `←` `→` | Move between chips. |
| `Delete` | Removes the marked chip. |

It is an ARIA combobox. Screen readers hear how many suggestions there are, and what was added or removed.

## In sandboxed extensions

An [extension of an entity page](../catalog/docs/entity-extensions.md) runs in a sandboxed frame, without cookies or storage. Pickers work there too. What the extension sees depends on its mode:

- **`kit`:** the page draws the picker. The extension sees the input's value, `input`, `change` and focus. It never sees the suggestions, the keys, or `kigumi:pick` and `kigumi:remove`.
- **`frame`,** and dialogs an extension opens: the picker runs in the frame, and its events reach the extension. The page makes the picker's requests as the user, and keeps the recent values.

The frame can ask the page only for picker requests and the list of named pickers. `configurePicker` in `picker.js` is for the sandbox alone. Don't call it.

## Who checks what

- **The picker** offers only what this user can see. A value they can't see is missing to them, like one that doesn't exist, so the answer gives nothing away.
- **The browser** checks nothing. Filter suggestions there only for looks.
- **The server that takes the value** decides. Workflow engines ask the same picker or selector again when a run starts, is retried or is run again. They refuse the run if they get no answer.
