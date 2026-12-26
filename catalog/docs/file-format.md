# Entity files

How to write catalog YAML: refs between entities, and the relations they make. [Entity kinds](kinds.md) has an example of each kind.

## Entity refs

A ref names an entity as `kind:namespace/name`, with the kind in lower case, such as `user:default/alice`.

In YAML you can write less when the field tells which kind it means:

```yaml
spec:
  owner: team-a                       # group:default/team-a
  system: shop/checkout               # system:shop/checkout
  dependsOn:
    - ledger                          # component:default/ledger
    - resource:postgres               # resource:default/postgres
```

- `name` is in the namespace `default`.
- `namespace/name` is in another one.
- `kind:name` names another kind than the field's own.

The API always answers with full refs.

## Relations

The catalog makes relations from ref fields, in both directions. Each entity lists them as `{type, targetRef}`, sorted by type, then target.

With `owner: team-a` on `payments`, the component has `ownedBy` to `group:default/team-a`, and the group has `ownerOf` to the component.

You can declare a membership on the user, the group or both. It gives one relation each way.

## Ref fields

A field under `spec`, the kinds that have it, and what it makes:

<!-- ref-fields -->
| Field | On | Kind when left out | Other kinds | Relation | Inverse |
|---|---|---|---|---|---|
| `owner` | Component, Instance, API, Resource, Environment, System, Domain, Workflow, Documentation, Schedule, Repository | `group` | `user` | `ownedBy` | `ownerOf` |
| `environment` | Component, Instance, Resource | `environment` |  | `inEnvironment` | `environmentOf` |
| `system` | Component, API, Resource | `system` |  | `partOf` | `hasPart` |
| `subcomponentOf` | Component | `component` |  | `partOf` | `hasPart` |
| `dependsOn` | Component, Resource | `component` | `resource` | `dependsOn` | `dependencyOf` |
| `providesApis` | Component | `api` |  | `providesApi` | `apiProvidedBy` |
| `consumesApis` | Component | `api` |  | `consumesApi` | `apiConsumedBy` |
| `repositories[].repository` | Component, Instance, API, Resource, System, Workflow, Documentation | `repository` |  | `usesRepository` | `repositoryOf` |
| `secretPaths[].store` | Component, Instance | `secretstore` |  | `usesSecretStore` | `secretStoreOf` |
| `instanceOf` | Instance | `component` | `resource` | `instanceOf` | `hasInstance` |
| `dependsOn` | Instance | `instance` | `component`, `resource` | `dependsOn` | `dependencyOf` |
| `domain` | System | `domain` |  | `partOf` | `hasPart` |
| `subsystemOf` | System | `system` |  | `partOf` | `hasPart` |
| `subdomainOf` | Domain | `domain` |  | `partOf` | `hasPart` |
| `parent` | Group | `group` |  | `childOf` | `parentOf` |
| `members` | Group | `user` |  | `hasMember` | `memberOf` |
| `memberOf` | User, ServiceAccount | `group` |  | `memberOf` | `hasMember` |
| `owner` | ServiceAccount, SecretStore | `group` |  | `ownedBy` | `ownerOf` |
| `secrets{}.store` | Workflow | `secretstore` |  | `usesSecretStore` | `secretStoreOf` |
| `triggers[].serviceAccount` | Workflow | `serviceaccount` |  | `runsAs` | `runsFor` |
| `triggers[].workflowRun.workflow` | Workflow | `workflow` |  | `triggeredBy` | `triggers` |
| `triggers[].repository.ref` | Workflow | `repository` |  | `triggeredBy` | `triggers` |
| `documents` | Documentation | `component` | any | `documents` | `documentedBy` |
| `siblings[].doc` | Documentation | `documentation` |  | `linksTo` | `linkedFrom` |
| `credentials.read.store` | Repository | `secretstore` |  | `usesSecretStore` | `secretStoreOf` |
| `credentials.write.store` | Repository | `secretstore` |  | `usesSecretStore` | `secretStoreOf` |
| `credentials.webhook.store` | Repository | `secretstore` |  | `usesSecretStore` | `secretStoreOf` |
| `sharedWith` | SecretStore | `group` |  | `sharedWith` | `usesSharedStore` |
<!-- /ref-fields -->

A ref to a kind the field doesn't take is left out, with a problem.
