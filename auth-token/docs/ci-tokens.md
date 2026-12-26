# Exchanging CI tokens

A token stored in a CI system's secrets lasts for weeks, and works from anywhere it leaks to. A CI job can do without one:

1. Its platform, such as GitHub Actions, signs an ID token. It names the repository, branch and environment the job runs for.
2. The job exchanges it here for a [service account](service-accounts.md) token that lasts an hour.

AWS, Google Cloud and Kubernetes call this workload identity federation. The contract is [`token-exchange.v1`](../../../kigumi/spec/capabilities/token-exchange.v1/openapi.yml), after RFC 8693.

## Set it up

Two parties must agree, each in a reviewed change: the operator accepts the platform, and the account's team trusts its pipeline.

### 1. Accept the platform

The operator adds the platform to this plugin's config, locked to the organisation:

```yaml
config:
  federation:
    issuers:
      - issuer: https://token.actions.githubusercontent.com
        name: github
        audience: https://kigumi.example.com
        claims: { repository_owner_id: "1234567" }   # every token must be acme's
        requireClaims: [repository_id]                # every rule must name a repository
```

| Field | Meaning |
|---|---|
| `issuer` | The platform, exactly as its tokens name it in `iss`. Required. |
| `audience` | What the tokens' `aud` must hold, such as this site's URL. Required. |
| `name` | A short name for metrics and lists. |
| `claims` | Claims every token of this platform must have. |
| `requireClaims` | Claims every trust rule must pin to a value. |
| `jwksUrl` | Where its keys are, if it publishes no discovery document. |
| `caFile` | A PEM file of extra CAs to trust, for a platform behind a private CA. Read when the config is applied. |

kigumi must reach the platform's discovery document and keys over HTTPS. See [the platforms](#platforms) for each one's `issuer`.

### 2. Trust the pipeline

The account's team adds a rule to its catalog entity:

```yaml
kind: ServiceAccount
metadata: { name: deploy-bot }
spec:
  owner: dev
  memberOf: [deployers]
  federation:
    - name: deploy-main
      issuer: https://token.actions.githubusercontent.com
      claims: { repository_id: "987654", ref: refs/heads/main, environment: production }
      maxLifetimeMinutes: 15
      permissions: [workflow.run.start, workflow.run.read]
```

- **Every claim must match,** and so must the platform's own `claims` from step 1.
- A claim is matched whole. `*` stands for any characters, as in `refs/heads/release-*`. A list matches any of its values.
- **A rule must pin every claim in `requireClaims`** with more than `*`. Otherwise it accepts nothing, and the plugin logs it.

A rule that can't work as written, such as one for a platform not accepted here, shows as a problem on the account in the catalog. `kigumi catalog validate --server` fails on it too. So the team learns in review, not when a pipeline is refused.

### 3. Exchange the token in the job

In GitHub Actions, with the kigumi CLI. The job needs `permissions: id-token: write`:

```sh
export KIGUMI_API_TOKEN=$(kigumi auth exchange --github-actions --audience https://kigumi.example.com --service-account serviceaccount:default/deploy-bot)
```

Or call the API. It needs no credential:

```http
POST /api/_cap/token-exchange.v1/exchange

{"subjectToken": "<the ID token>", "serviceAccount": "serviceaccount:default/deploy-bot"}
```

The new token lasts the shortest of:

- `federation.maxLifetimeMinutes`
- the rule's `maxLifetimeMinutes`
- what the job asks for

It gets the rule's `scopes` and `permissions`, and the job can ask for fewer. **A rule with neither gives a token that can do all the account can.** As with [any token](access.md#what-you-can-choose), the account must hold those permissions.

## Pin what nobody can take over

- **Pin ids, not names.** A renamed or deleted organisation or repository frees its name. Whoever registers it next gets tokens with that name.

  | Platform | Lock the issuer to | Pin in every rule |
  |---|---|---|
  | GitHub | `repository_owner_id` | `repository_id` |
  | GitLab | `namespace_id` | `project_id` |

  You can add names (`repository`, `project_path`) to make a rule easier to read, but never use them alone.

- **Pin a review for production.** A branch or tag claim tells what was pushed, not that anyone approved it. Use a claim the platform grants only after a review. A pull request's job then can't get the production account's token.
  - GitHub: `environment`, for an environment with required reviewers and its own branch rules.
  - GitLab: `ref_protected: "true"` with `environment`.

- **Use kigumi's URL as the audience.** A token meant for a cloud provider or Vault is then refused here, and one meant for kigumi is refused there.
- **Keep it short and narrow.** Set `maxLifetimeMinutes` to what the job takes, and `scopes` and `permissions` to what it calls.
- **Use one service account per environment,** so no rule spans development and production.

## Platforms

The issuer is the CI platform itself, so nothing extra runs beside kigumi. The demo's `ciissuer` stands in for one. Never deploy it.

| Platform | `issuer` |
|---|---|
| GitHub Actions | `https://token.actions.githubusercontent.com` |
| GitHub Enterprise Server | `https://<host>/_services/token` |
| GitLab | `https://gitlab.com`, or your instance's URL |
| CircleCI | `https://oidc.circleci.com/org/<organization id>` |
| Buildkite | `https://agent.buildkite.com` |
| Bitbucket Pipelines | `https://api.bitbucket.org/2.0/workspaces/<workspace>/pipelines-config/identity/oidc` |
| Kubernetes | The cluster's service account issuer |

How the job gets its token, and the flag to give `kigumi auth exchange`:

| Platform | In the job | Flag |
|---|---|---|
| GitHub, both kinds | `permissions: id-token: write` | `--github-actions --audience <url>` |
| GitLab | `id_tokens: { KIGUMI_ID_TOKEN: { aud: <url> } }` | `--token-env KIGUMI_ID_TOKEN` |
| CircleCI | Nothing. Its audience is the organization id, so set `audience` to that. | `--token-env CIRCLE_OIDC_TOKEN_V2` |
| Buildkite | `buildkite-agent oidc request-token --audience <url>`, into a file | `--token-file` |
| Bitbucket Pipelines | `oidc: true` on the step | `--token-env BITBUCKET_STEP_OIDC_TOKEN` |
| Kubernetes | A projected service account token with `audience: <url>` | `--token-file` |

### GitLab behind a company CA

The operator's config:

```yaml
issuers:
  - issuer: https://gitlab.acme.internal
    name: gitlab
    audience: https://kigumi.acme.internal
    caFile: /etc/kigumi/ca/acme-root.pem
    claims: { namespace_id: "42" }
    requireClaims: [project_id]
```

The account's rule:

```yaml
federation:
  - name: release
    issuer: https://gitlab.acme.internal
    claims: { project_id: "1337", ref_protected: "true", environment: production }
```

### Kubernetes

This works for any pod, such as those of Argo Workflows or Tekton. The API server is the issuer. Find its name with:

```sh
kubectl get --raw /.well-known/openid-configuration
```

Managed clusters (EKS, GKE, AKS) publish their keys on a public URL. For any other cluster:

1. Let kigumi read the discovery document and keys without a credential:

   ```sh
   kubectl create clusterrolebinding oidc-discovery \
     --clusterrole=system:service-account-issuer-discovery --group=system:unauthenticated
   ```

2. Set `caFile` to the cluster's CA. When kigumi runs in the cluster, that is `/var/run/secrets/kubernetes.io/serviceaccount/ca.crt`.

A rule pins the pod's service account, its `sub`:

```yaml
federation:
  - name: argo-deploy
    issuer: https://kubernetes.default.svc.cluster.local
    claims: { sub: "system:serviceaccount:ci:deployer" }
```

The pod mounts a token for kigumi:

```yaml
volumes:
  - name: kigumi-token
    projected:
      sources:
        - serviceAccountToken: { audience: https://kigumi.acme.internal, path: token, expirationSeconds: 600 }
```

## When a job is refused

The job only gets `400 invalid_grant`, so nobody can probe the rules. The reason is in the log line `token exchange refused`, with `result`, `detail`, `issuer`, `account` and `subject`. The metric `auth_token_exchanges_total` counts the same results:

| `result` | Why |
|---|---|
| `untrusted_issuer` | The platform isn't in `federation.issuers`. |
| `invalid_token` | A bad signature, the wrong audience, or times that don't fit. |
| `issuer_claims` | It lacks the `claims` every token of the platform must have. |
| `replay` | It was exchanged before. |
| `no_account` | There is no such service account. |
| `no_rule` | None of the account's rules accepts it. |
| `too_many` | The account has `federation.maxInForce` exchanged tokens in force. The job gets `400 too_many_tokens`. |
| `bad_request` | The request is malformed, or asks for more than the rule or the account allows. The job is told which. |
| `unavailable` | A fault here or at the platform. The job gets `503`. |

The plugin keeps a platform's keys for an hour, and longer while the platform is down.

### What the plugin checks

The platform's token must:

- be signed with a key the platform publishes (`RS*`, `PS*` or `ES*`), never a shared secret
- name the configured audience
- not have expired, end within a day, and not be issued in the future, give or take a minute
- carry the platform's `claims`
- not have been exchanged before, by its `jti`

Then the account must exist, and one of its rules must accept the token.

The plugin remembers exchanged tokens in its database until they expire. So a restart or another replica of the plugin doesn't accept one again. While the database is away, every exchange gets `503`.

## See and revoke CI tokens

An exchanged token is an ordinary token of the account, but listed apart, since a busy pipeline makes one each run.

On the account's page, **CI jobs** shows each trust rule:

- what it accepts, or why it accepts nothing
- how many of its tokens are in force and kept
- its latest job, with the repository and branch or tag
- its tokens when you ask, with the claims they came from

A rule removed from the catalog still shows while its tokens are kept (`federation.historyDays`).

On the page of everyone's tokens, set the filter to CI jobs. The leaked-token finder finds them too.

### When a pipeline is compromised

1. Change the rule in the catalog, so the pipeline gets no new tokens.
2. Choose **Revoke** to end one rule's tokens, or **Revoke all** for every CI token of the account.

In the API, step 2 is:

```http
DELETE /api/tokens/tokens?user=<account>&origin=exchanged&rule=<rule>
```

Leave `rule` out to end them all.
