# secret-store-vault

Connects kigumi to [Vault](https://developer.hashicorp.com/vault) or [OpenBao](https://openbao.org). Teams see which secrets they have, how they are and where to find them.

**kigumi never reads a value.** It signs in with a role that sees names and dates. The plugin checks that role before each folder and secret it asks for. If the role could read or change values there, the store is no longer used.

| You want to | Read |
|---|---|
| Connect your Vault | [Quick start](#quick-start) |
| Set it up for production | [Secrets](../guides/secrets.md) |
| Decide what each team can use | [Limits](#limits) |
| Declare a team's secrets | [SecretStores](#secretstores) |
| Find out why a store isn't ready | [If a store isn't ready](#if-a-store-isnt-ready) |

## Quick start

This connects a team called `payments`, whose secrets are in `teams/payments` of the mount `secret`. kigumi runs in Kubernetes.

1. Write a policy that sees names and dates only, `kigumi-payments.hcl`:

   ```hcl
   path "secret/metadata/teams/payments/*" {
     capabilities = ["read", "list"]
   }
   path "secret/subkeys/teams/payments/*" {
     capabilities = ["read"]
   }
   ```

2. Make a role with it, for kigumi's service account:

   ```sh
   vault policy write kigumi-payments kigumi-payments.hcl
   vault write auth/kubernetes/role/kigumi-payments \
     bound_service_account_names=kigumi \
     bound_service_account_namespaces=kigumi \
     audience=vault \
     token_policies=kigumi-payments \
     token_ttl=15m
   ```

   The plugin's pod needs a token for that `audience`. [Run the plugin in its own pod](../guides/secrets.md#2-run-the-plugin-in-its-own-pod) shows how to mount one. Vault 1.21 and later refuse a role without an audience.

3. Configure the connection in `kigumi.yml`:

   ```yaml
   plugins:
     - name: secret-store-vault
       config:
         connections:
           - name: vault
             address: https://vault.example.com
             auth:
               method: kubernetes
               tokenFile: /run/secrets/vault/token
             defaults:
               mount: secret
             userLogin:
               method: oidc
             allow:
               - owners: [default/*]
                 paths: ["teams/{owner.name}"]
                 roles: ["kigumi-{owner.name}"]
   ```

4. Add the team's store to the catalog:

   ```yaml
   apiVersion: kigumi/v1
   kind: SecretStore
   metadata:
     name: payments-prod
   spec:
     owner: payments
     connection: vault
     path: teams/payments/prod
     parameters:
       role: kigumi-payments
   ```

The tools that need a value read it with their own role, never with kigumi's.

## Limits

A `SecretStore` is written by a team, so `allow` decides what it can name. Without a rule that allows it, a store isn't used.

| Field | What it allows |
|---|---|
| `owners` | Groups: `payments` is `default/payments`, `team-a/*` is every group of a namespace, and `*/*` is every group. |
| `paths` | Folders the stores can start at or under. `/` is the whole mount. |
| `mounts` | Mounts, by their exact name. Without it, only `defaults.mount`. |
| `roles` | Roles, by their exact name. Without it, only `defaults.role`. |

- **One rule must allow all of a store.** A path from one rule never goes with a role from another.
- **Whole folders only.** `teams/pay` doesn't allow `teams/payments`.
- **Placeholders:** `{owner.name}` and `{owner.namespace}` are the owner group's, in paths, mounts and roles.

If a rule's owners are in several namespaces, `{owner.name}` alone would give two groups with one name the same place. The plugin then asks for the namespace too:

```yaml
allow:
  - owners: ["*/*"]
    paths: ["teams/{owner.namespace}/{owner.name}"]
    roles: ["kigumi__{owner.namespace}__{owner.name}"]
```

In one name, keep the two apart with `-`, `_` or `.` in a form that your group names don't have, such as `__`. A group whose name has it is refused.

## SecretStores

| Parameter | What it is |
|---|---|
| `mount` | Where the key-value engine is mounted. Default `defaults.mount`. |
| `role` | The role kigumi signs in with. Default `defaults.role`. |

- **Only version 2 of the key-value engine works.** Version 1 keeps no dates, and lets nobody see a name without its value.
- **`path` is as `vault kv` takes it,** without `data/` or `metadata/`.
- **To say when a secret should be changed,** set `rotate-by` in its custom metadata:

  ```sh
  vault kv metadata put -mount=secret -custom-metadata=rotate-by=2027-06-30 teams/payments/prod/github
  ```

## Configuration

`connections` is required. Each has:

| Option | What it does |
|---|---|
| `connections[].name` | What SecretStores call it. |
| `connections[].type` | `vault` (the default) or `openbao`. |
| `connections[].title` | Its name for people. Default `Vault` or `OpenBao`. |
| `connections[].address` | Where the plugin reaches it. `https`, except on this machine. |
| `connections[].url` | Where people reach it, if that is another address. |
| `connections[].namespace` | The Vault or OpenBao namespace. |
| `connections[].caFile` | A PEM file with your own certificate authorities, added to the system's. |
| `connections[].auth` | How the plugin [signs in](#sign-in). |
| `connections[].defaults` | The `mount` and `role` of stores that name none. |
| `connections[].userLogin` | How people sign in: `method`, and `path` and `role` if they need them. Only for the command kigumi shows. |
| `connections[].allow` | The [limits](#limits). |

## Sign in

| `auth.method` | How it signs in | `auth.tokenFile` |
|---|---|---|
| `kubernetes` | With the pod's service account, as the store's role | Default the token Kubernetes mounts |
| `jwt` | With a JWT, as the store's role | Required |
| `token` | With one Vault token for every store. Stores then have no `role` | Required. Something else must renew it, such as Vault Agent |

`auth.path` is where the method is mounted, if not at its own name. The file is read each time, so it can change without a restart.

With `kubernetes` and `jwt`, the plugin has a token for each role. It replaces them before they end, and revokes them when it stops.

## Permissions

With a permission plugin, grant this one `catalog.entity.read` on every `SecretStore`, and on the groups that own them. It reads each store from the catalog itself, to hold it to `allow`:

```yaml
apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: plugin-reader}
spec:
  permissions: [catalog.entity.read]
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: secret-store-vault-reads-stores}
spec:
  role: plugin-reader
  plugins: [secret-store-vault]
  resources: {types: [catalog-entity], kinds: [secretstore, group]}
```

If it can't read a store's owner, the store isn't ready, and the message says so.

## If a store isn't ready

| Reason | What to do |
|---|---|
| `notAllowed` | No rule in `allow` covers the store's owner, path, mount and role together. Add one, or change the store. |
| `badPath`, `badParameter` | Correct the store. |
| `signInRefused` | Check that the role exists, and that it takes the plugin's service account or JWT. |
| `noAccess` | The mount doesn't exist, or the policy misses a rule. Compare it with the [quick start](#quick-start). Roles without Vault's `default` policy also need `update` on `sys/capabilities-self`. |
| `canReadValues` | The policy opens something under `data/`, `delete/`, `undelete/` or `destroy/`, or lets the role change `metadata/`. Remove that. |
| `unsupported` | The mount isn't a key-value engine of version 2. |
| `unreachable` | Vault is down or sealed. It is tried again. |

The plugin's health has a condition for each connection, such as `ConnectionVault`, that says whether Vault answers.

## Metrics

| Metric | What it counts |
|---|---|
| `secret_store_vault_requests_total` | Calls to Vault, by `connection`, `operation` and `result`. |
| `secret_store_vault_request_duration_seconds` | How long they took, by `connection` and `operation`. |

Labels never hold a path. Neither do logs and traces.

## Development

The tests use a fake Vault. To run the same ones against a real one, start it in dev mode:

```sh
podman run --rm -p 127.0.0.1:18200:8200 -e VAULT_DEV_ROOT_TOKEN_ID=dev-root docker.io/hashicorp/vault

SECRET_STORE_VAULT_TEST_ADDR=http://127.0.0.1:18200 SECRET_STORE_VAULT_TEST_TOKEN=dev-root \
  go test -run TestRealVault .
```

For OpenBao, use the image `docker.io/openbao/openbao` with `BAO_DEV_ROOT_TOKEN_ID`.
