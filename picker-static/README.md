# picker-static

Pickers of fixed lists you write in kigumi.yml, such as cloud regions, machine sizes or cost centres. Use them on plugin pages and in Workflow forms, where people pick from the list instead of typing.

- **Narrow the list** with parameters, such as only the regions of one cloud.
- **Limit it to groups:** the whole picker, or single items.
- **Checked when a run starts:** a value that isn't on the list, or that the user can't see, is refused.

It provides `picker.v1`.

## Quick start

```yaml
plugins:
  - name: picker-static
    run: ./kigumi-plugins/picker-static/bin/picker-static
    config:
      pickers:
        regions:
          label: Cloud region
          params:
            - name: cloud
              description: aws or gcp
          items:
            - { value: eu-west-1, label: Europe (Ireland), group: AWS, tags: { cloud: aws } }
            - { value: us-east-1, label: US East (N. Virginia), group: AWS, tags: { cloud: aws } }
            - { value: europe-west1, label: Belgium, group: GCP, tags: { cloud: gcp } }
            - { value: cn-north-1, label: China (Beijing), group: AWS, tags: { cloud: aws }, groups: [platform] }
```

Use it in a Workflow field:

```yaml
spec:
  fields:
    REGION:
      picker:
        source: picker-static/regions
        params:
          cloud: "{spec.cloud}"   # from the entity the run is for
```

Or on a page:

```html
<kigumi-picker source="picker-static/regions" cloud="aws"><input name="region"></kigumi-picker>
```

To give a picker a short name that everyone uses, add it to kigumi.yml's `pickers`: see [Named pickers](../guides/pickers.md#named-pickers).

## What it offers

**Order.** The items come in your order. When people type, items whose value or label starts with the text come first. It is looked for in the value, label, description and group, in any case.

**Parameters.** An item is offered when one of its tags matches, for each parameter given. Several values are separated by commas. Without a parameter, every item is offered.

**What can't be picked.** An item with `disabled` is listed with its reason, but can't be picked. When a field already has an item that doesn't match the parameters, it shows by name, marked as not offered.

**Who sees what.**

- People see only the pickers they can use. Others answer `404 picker_not_found`.
- An item someone can't see is missing to them, like one that doesn't exist.
- Core and other plugins, when they check a configuration, see every picker in the listing but no items.

**Other fields of a form** (`depends`) don't narrow these lists.

**Changes** to the configuration apply when core sends them. One with a mistake is refused, and the pickers stay as they were.

## Configuration

| Key | Default | Description |
|---|---|---|
| `pickers` | | The pickers, by id, at least one and at most 200. An id is lowercase letters, digits and hyphens; pages and Workflows name a picker `picker-static/<id>` |

Each picker:

| Key | Description |
|---|---|
| `pickers.<id>.label` | What the picker is called, such as Cloud region. Required |
| `pickers.<id>.description` | A line about the picker, shown where pickers are listed |
| `pickers.<id>.groups` | Only members of these groups may use the picker. A name, such as `platform`, or a ref, such as `group:default/platform`. Left out, everyone who is signed in |
| `pickers.<id>.params[].name` | A parameter that narrows what the picker offers, such as `cloud`: lowercase letters, digits and hyphens. Not `q`, `limit`, `cursor`, `value` or `values`, which are picker.v1's own |
| `pickers.<id>.params[].description` | What the parameter narrows to, such as aws or gcp |
| `pickers.<id>.items[]` | What the picker offers, 1 to 10000, in this order |

Each item:

| Key | Description |
|---|---|
| `pickers.<id>.items[].value` | What a field takes. Required, unique, at most 512 characters, no commas (they separate the values of a field that takes several) and no space at either end |
| `pickers.<id>.items[].label` | What people see. Default the value |
| `pickers.<id>.items[].description` | A second line under the label |
| `pickers.<id>.items[].group` | A heading the item is listed under, such as AWS |
| `pickers.<id>.items[].tags` | The values of each parameter the item is offered for: a string or a list, such as `{cloud: aws}`. Only parameters the picker declares |
| `pickers.<id>.items[].groups` | Only members of these groups see the item, as `pickers.<id>.groups`. Left out, everyone who may use the picker |
| `pickers.<id>.items[].disabled` | Why the item is listed but can't be picked, such as Full until March |

## Development

```sh
make build
make test
```
