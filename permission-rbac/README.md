# permission-rbac

kigumi plugin providing `permission.v1`: roles, role bindings and allow/deny
policies, loaded from YAML files. Skeleton only; completed together with the
HTTP server.

## Policy documents

YAML files (`*.yaml`, `*.yml`, recursive, multi-document) under the configured
directory. Kinds: `Role`, `RoleBinding`, `Policy`, all with
`apiVersion: kigumi/v1` and `metadata.name`. Symlinks are never followed. If any
document has a problem the whole reload is rejected and the previous policy set
stays in force.

## Config

- `sources`: array with at least one `{"files": {"dir": "<path>"}}`
- `pollInterval`: duration string, default `10s`, minimum `1s`
- `resourceGrants.allowedPermissions`: array of permission patterns, default `[]`
