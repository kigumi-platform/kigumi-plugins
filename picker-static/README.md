# picker-static

Pickers of fixed lists you write in kigumi.yml, such as cloud regions, machine sizes or cost centres. Use them on plugin pages and in Workflow forms, where people pick from the list instead of typing.

It provides `picker.v1`.

- **Narrowed by parameters:** tag items, and a field shows only those that match, such as the regions of one cloud.
- **Limited to groups:** a whole picker, or single items, for some groups only.
- **Checked when a run starts:** a Workflow engine asks the picker about each value, so a value that isn't on the list, or that the user can't see, is refused.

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

Or on a page, `<kigumi-picker source="picker-static/regions" cloud="aws"><input name="region"></kigumi-picker>`. To give a picker a short name everyone uses, add it to kigumi.yml's `pickers`, as in the [pickers guide](../guides/pickers.md).

## What it offers

- Suggestions are the items in their order. What people type matches the value, label, description and group, without case; items whose value or label start with it come first.
- A parameter takes values comma-separated. An item is offered when, for each parameter given, one of its tags is among them. Without the parameter, every item is offered.
- `values`, the other fields of a form, doesn't narrow a static list and is ignored.
- An item someone can't see is missing to them. One that is there but not offered with the parameters given, or one with `disabled`, is listed but can't be picked.
- People see only the pickers they may use; other pickers answer `404 picker_not_found`. Core, checking kigumi.yml's named pickers, and a plugin asking for itself, such as the workflows plugin checking a Workflow, see every picker in the listing but no items.
- A change to the configuration applies when core sends it. A bad one is refused, and the pickers stay as they were.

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
