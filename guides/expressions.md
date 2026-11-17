# Expressions

What you write in config and catalog files that kigumi works out for you, and in which language. There are two: CEL conditions, which decide, and field templates, which fill text in from an entity. kigumi has no scripting language: no Python or JavaScript runs on the server for you.

| Where | What it does | Language |
|---|---|---|
| permission-rbac `when` on a RoleBinding or a Policy's rule | decides whether the rule applies | [CEL](#conditions-cel) |
| catalog-validation a ValidationRule's `spec.expression` | decides whether an entity passes the rule | [CEL](#conditions-cel) |
| workflow-dagu `labels` in config, a Workflow's `spec.labels` | the labels a run gets, so its entity can find it | [template](#templates) |
| catalog-dagu `labels` in config | the labels an entity's runs carry | [template](#templates) |
| a Workflow's `spec.prefill` (workflows) | form fields filled in from the entity the form is opened for | [template](#templates) |
| what a workflow writes, such as a new repository | your tool, such as gomplate or cookiecutter, run by the workflow | [your own](../workflow-dagu/README.md#templates) |

Which entities something applies to, such as an entity tab's `match` or a Workflow's `spec.targets`, is a selector of kinds, types and annotations, not an expression.

## Conditions (CEL)

A `when` is a [CEL](https://cel.dev) expression that returns a bool, such as `ref(resource.spec.owner, "group") in user.groups`, `ownerDepth >= 0` or `activeDuring("kigumi-system/change-freeze")`, true while that [Schedule](../../kigumi/docs/catalog-entities.md#schedule) is. Its variables, its functions, its cost limit and how a missing field behaves are in [Conditions](../permission-rbac/docs/policies.md#conditions-cel) of the policy reference.

A ValidationRule's `expression` is CEL too, over the one variable `entity`, true when the entity passes, such as `has(entity.spec.environment)`; see [catalog-validation](../catalog-validation/README.md#expressions). The functions the two share, `ref` and `tier`, are one implementation, [`sdk/go/celx`](../sdk/README.md#celx), so they mean the same in both.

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
| `{values.<field>}` | what the form gave a field, where a template is filled in for a run: workflow-dagu's labels |
<!-- /fields -->

- A field with no value, or an empty one, leaves the template without a value. What that means is up to where it is used: a label is left out, a prefilled field is left to the user.
- `spec.<path>` reads a string only; a number, list or map is no value.
- A field that is not one of these, a `{` without its `}` and a `}` without its `{` are errors, as is a template longer than 1000 characters. There is no escape: a template cannot hold a literal brace.
- Dagu lowercases label values, and takes only letters, digits, `_`, `.`, `/` and `-`: a label whose value has anything else is an error.

Plugins written in Go use the same templates through [`sdk/go/entitytemplate`](../sdk/README.md#entitytemplate).
