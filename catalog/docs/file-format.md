# Entity files

How catalog YAML is written: the document shape, entity refs and the relations computed from them. Each kind's fields are in [kinds.md](kinds.md).

## Entity refs

Refs are `kind:namespace/name` with a lowercase kind, for example `user:default/alice`. In YAML you may write short forms, where the field implies the kind: `name`, `namespace/name` or `kind:name`. The API always returns full refs.

| Field | Implied kind |
|---|---|
| `owner` | group |
| `system` | system |
| `environment` | environment |
| `domain` | domain |
| `dependsOn` | component |
| `providesApis`, `consumesApis` | api |
| `memberOf` | group |
| `members` | user |
| `parent` | group |
| `documents` | component |

<!-- ref-fields -->
`owner` applies to Component, Instance, API, Resource, Environment, System, Domain, ServiceAccount, Workflow, Documentation, Schedule and Repository; `environment` to Component, Instance and Resource; `system` to Component, API and Resource; `subcomponentOf` to Component; `dependsOn` to Component, Instance and Resource; `providesApis` to Component; `consumesApis` to Component; `repositories[].repository` to Component, Instance, API, Resource, System, Workflow and Documentation; `instanceOf` to Instance; `domain` to System; `subsystemOf` to System; `subdomainOf` to Domain; `parent` to Group; `members` to Group; `memberOf` to User and ServiceAccount; `triggers[].serviceAccount` to Workflow; `triggers[].workflowRun.workflow` to Workflow; `triggers[].repository.ref` to Workflow; `documents` to Documentation; `siblings[].doc` to Documentation.
<!-- /ref-fields -->

## Relations

Relations are computed from the spec fields, in both directions, and listed on each entity as `{type, targetRef}` sorted by type then target.

| Spec field | Relation | Inverse |
|---|---|---|
| `owner` | `ownedBy` | `ownerOf` |
| `system`, `System.domain` | `partOf` | `hasPart` |
| `environment` | `inEnvironment` | `environmentOf` |
| `dependsOn` | `dependsOn` | `dependencyOf` |
| `providesApis` | `providesApi` | `apiProvidedBy` |
| `consumesApis` | `consumesApi` | `apiConsumedBy` |
| `User.memberOf`, `Group.members` | `memberOf` / `hasMember` | the other one |
| `Group.parent` | `childOf` | `parentOf` |
| `Documentation.documents` | `documents` | `documentedBy` |

Declaring a membership on both the user and the group gives one relation each way, not two.
