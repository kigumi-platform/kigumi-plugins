# workflows

The Workflows page of [kigumi](https://kigumi.sadman.xyz/kigumi): pick a catalog [`Workflow`](../catalog/docs/kinds.md#workflow), fill in its form page by page, review it and start it. The last page links to the run.

It lists the `Workflow` entities the user may read and calls the `workflow.v1` provider each one names in `spec.engine`, such as [`workflow-dagu`](../workflow-dagu/README.md). The engine gives the fields and checks the user and the values; `spec.steps` puts the fields on pages. A field in no step goes on a last page, so none is out of reach, and without `steps` they share one page.

The list groups workflows by `spec.type`, a short ID such as `cicd`. `categories` sets the sections, their titles and their order, and workflows of any other type come last under Other, with those without a type. Without `categories` each type gets a section, its heading made from the ID.

## Entity tab

With `entityTab`, entities it matches get a Workflows tab listing the workflows that target them. A workflow says which in `spec.targets`, and `spec.prefill` fills form fields from the entity:

```yaml
kind: Workflow
spec:
  targets:
    - {kinds: [component], types: [service]}
  prefill:
    SERVICE: "{name}"
    ENV: "{labels.env}"
```

A workflow shows if any target matches, and one without `targets` only on the Workflows page. A target is a `match` like `entityTab`'s, and a template has the fields of [`catalog-dagu`'s](../catalog-dagu/README.md#matching-runs-to-entities). A card opens the form for that entity in a dialog over its page, with prefilled fields locked; a field the entity has no value for stays open. The lock is in the form: the engine checks a run as it does any other.

## Configuration

```yaml
plugins:
  - name: workflows
    run: ./kigumi-plugins/workflows/bin/workflows
    config:
      categories:
        - {type: scaffold, title: Scaffold}
        - {type: cicd, title: CI/CD}
      entityTab:
        match: {kinds: [component], types: [service]}
```

| Key | Default | Meaning |
|---|---|---|
| `categories` | none | The list's sections, in order: each a `type`, as in `spec.type`, and the `title` to show. |
| `entityTab.match` | no tab | The entities that get the tab: `kinds`, `types` and `annotations`, as in a `catalog-entity-ui.v1` extension. |

## Build and test

```sh
make build
make test
```
