# workflows

The Workflows page of [kigumi](https://kigumi.sadman.xyz/kigumi): pick a catalog [`Workflow`](../catalog/docs/kinds.md#workflow), fill in its form page by page, review it and start it. The last page links to the run.

It lists the `Workflow` entities the user may read and calls the `workflow.v1` provider each one names in `spec.engine`, such as [`workflow-dagu`](../workflow-dagu/README.md). The engine gives the fields and checks the user and the values; `spec.steps` puts the fields on pages. A field in no step goes on a last page, so none is out of reach, and without `steps` they share one page.

The list groups workflows by `spec.type`, a short ID such as `cicd`. `categories` sets the sections, their titles and their order, and workflows of any other type come last under Other, with those without a type. Without `categories` each type gets a section, its heading made from the ID.

## Configuration

```yaml
plugins:
  - name: workflows
    run: ./kigumi-plugins/workflows/bin/workflows
    config:
      categories:
        - {type: scaffold, title: Scaffold}
        - {type: cicd, title: CI/CD}
```

| Key | Default | Meaning |
|---|---|---|
| `categories` | none | The list's sections, in order: each a `type`, as in `spec.type`, and the `title` to show. |

## Build and test

```sh
make build
make test
```
