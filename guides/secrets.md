# Secrets

Set up kigumi with Vault or OpenBao in production, on Kubernetes. Four parties take part, and each has its own access:

| Who | Signs in as | Can |
|---|---|---|
| kigumi | A role for each team, such as `kigumi-payments` | See names and dates |
| A team's tools, such as a workflow step | The team's own role | Read the team's values |
| People | Themselves, in Vault | What Vault gives them |
| Whoever installs kigumi | Vault Agent or External Secrets | Put kigumi's own passwords in files |

kigumi never has a value of a team's secret, so someone who breaks into kigumi doesn't get them.

To try it without a cluster, run [the demo](../examples/demo/README.md#secrets).

## 1. Give kigumi names and dates

For each team, write a policy that opens `metadata` and `subkeys`, and nothing under `data`:

```hcl
# kigumi-payments.hcl
path "secret/metadata/teams/payments/*" {
  capabilities = ["read", "list"]
}
path "secret/subkeys/teams/payments/*" {
  capabilities = ["read"]
}
```

```sh
vault policy write kigumi-payments kigumi-payments.hcl
vault write auth/kubernetes/role/kigumi-payments \
  bound_service_account_names=kigumi-secret-store-vault \
  bound_service_account_namespaces=kigumi \
  audience=vault \
  token_policies=kigumi-payments \
  token_ttl=15m
```

If you give such a role too much, kigumi stops using the store and says so. See [If a store isn't ready](../secret-store-vault/README.md#if-a-store-isnt-ready).

## 2. Run the plugin in its own pod

Vault knows kigumi by a Kubernetes service account. Only `secret-store-vault` needs one, so give it a pod of its own. Then no other plugin can sign in to Vault as kigumi.

These are the parts of its Deployment that matter here. [Containers](../../kigumi/docs/containers.md#limits-and-security-settings) has the limits and security settings:

```yaml
spec:
  serviceAccountName: kigumi-secret-store-vault
  automountServiceAccountToken: false      # it doesn't call the Kubernetes API
  containers:
    - name: secret-store-vault
      env:
        - {name: KIGUMI_PLUGIN_NAME, value: secret-store-vault}
        - {name: KIGUMI_CORE, value: "http://kigumi:8080"}
        - {name: KIGUMI_TOKEN_FILE, value: /run/secrets/kigumi/token}
      volumeMounts:
        - {name: vault-token, mountPath: /run/secrets/vault, readOnly: true}
        - {name: kigumi-token, mountPath: /run/secrets/kigumi, readOnly: true}
  volumes:
    - name: vault-token
      projected:
        sources:
          - serviceAccountToken: {path: token, audience: vault, expirationSeconds: 600}
    - name: kigumi-token
      secret: {secretName: secret-store-vault-token}
```

The token in `vault-token` works only for Vault, and Kubernetes replaces it before it ends.

In `kigumi.yml`:

```yaml
plugins:
  - name: secrets
    url: http://secrets:8080
    tokenFile: /run/secrets/secrets-token
  - name: secret-store-vault
    url: http://secret-store-vault:8080
    tokenFile: /run/secrets/secret-store-vault-token
    config:
      connections:
        - name: vault
          address: https://vault.example.com
          auth:
            method: kubernetes
            tokenFile: /run/secrets/vault/token    # in the plugin's pod
          defaults: {mount: secret}
          userLogin: {method: oidc}
          allow:
            - owners: [default/*]
              paths: ["teams/{owner.name}"]
              roles: ["kigumi-{owner.name}"]
```

Let the plugin's pod reach only core and Vault, with a NetworkPolicy.

## 3. Keep production apart

Give each environment its own folder and its own store:

```yaml
apiVersion: kigumi/v1
kind: SecretStore
metadata: {name: payments-prod}
spec:
  owner: payments
  connection: vault
  path: teams/payments/prod
  parameters: {role: kigumi-payments}
```

Then an [Instance](../catalog/docs/kinds.md#instance) names the folder of its environment in `spec.secretPaths`.

For a stronger wall, use one or more of these:

- **A role for each environment.** Production gets `kigumi-payments-prod`, which sees only `teams/payments/prod`. Add it to `roles` in `allow`.
- **Another mount or Vault.** Add a second connection for it, with its own `allow`.
- **Fewer people.** Allow `secrets.secret.discover` on production stores only for those who need the names.

A workflow that uses production secrets should be a workflow of its own. Decide who starts it with [a policy](../permission-rbac/docs/policies.md).

## 4. Let people see their names

This policy lets each team see what is in its own stores:

```yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: owners-see-their-secrets}
spec:
  rules:
    - effect: allow
      subjects: ["*"]
      permissions: [secrets.secret.discover]
      resources: {types: [catalog-entity], kinds: [secretstore]}
      when: ownerDepth == 0
```

The two plugins also read the catalog as themselves. See what to grant [secrets](../secrets/README.md#permissions) and [secret-store-vault](../secret-store-vault/README.md#permissions).

## 5. Read a value in a workflow

Name the secret in the Workflow:

```yaml
spec:
  owner: payments
  secrets:
    registryToken: {store: payments-prod, key: registry, property: token}
```

The run is told where the secret is. Its step signs in to Vault with the team's role and reads the value. That role is separate from kigumi's:

```hcl
# payments-deployer.hcl
path "secret/data/teams/payments/prod/*" {
  capabilities = ["read"]
}
```

Bind it to the service account the team's steps run as, in the team's own namespace. If all teams' steps run as one account, any team can read what any other can.

[Writing DAGs](../workflow-dagu/docs/writing-dags.md#secrets) has the step.

## 6. kigumi's own secrets

A database password or an OIDC client secret is what kigumi needs to start. So it can't come from a SecretStore, which works only once kigumi runs. Put those in files and name them in `kigumi.yml`, with options such as `clientSecretFile` and `tokenFile`.

Two common ways to fill the files from Vault:

- **Vault Agent** writes them into the pod, and keeps them current.
- **External Secrets Operator** copies them to a Kubernetes Secret, which you mount:

  ```yaml
  apiVersion: external-secrets.io/v1
  kind: ExternalSecret
  metadata: {name: kigumi-oidc, namespace: kigumi}
  spec:
    refreshInterval: 1h
    secretStoreRef: {name: vault-backend, kind: SecretStore}
    target: {name: kigumi-oidc}
    data:
      - secretKey: client-secret
        remoteRef: {key: platform/kigumi/oidc, property: client-secret}
  ```

External Secrets has a kind called `SecretStore` too. It is a Kubernetes resource, and has nothing to do with kigumi's.

Keep these outside every path in `allow`, such as in `platform/`. No team can then point a store at them.

## If Vault is down

| What | Meanwhile |
|---|---|
| Pages | Show the last known state with its time. A secret doesn't show as missing. |
| Folders | Can't be opened, and the page says why. |
| Starting a workflow | Works. Its step fails when it reads the value. |
| Pull requests | Get a warning, not an error. |

Everything works again by itself once Vault answers. When Vault restarts, unseal it first.
