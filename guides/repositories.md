# Repositories

A `Repository` says where code, configuration, images or charts are kept. Entities name the repositories they are kept in, with their folder in a monorepo.

kigumi only declares this. CI and other tools read it, and act with their own access.

```yaml
apiVersion: kigumi/v1
kind: Repository
metadata: {name: acme-platform}
spec:
  type: git                                   # git, oci or helm
  url: https://github.com/acme/platform
  sshUrl: git@github.com:acme/platform.git
  owner: platform
  defaultBranch: main
  credentials:
    read: {store: platform-secrets, key: repos/acme-platform, property: token}   # a SecretStore, and a key in it
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: receipts}
spec:
  owner: billing
  repositories:
    - {repository: acme-platform, path: services/receipts}
```

The page of `acme-platform` then lists `receipts` under **Used by**. [Entity kinds](../catalog/docs/kinds.md#repository) has more on the kind.

## Declaring repositories

- **One Repository per repository is the usual way.** Teams that share a monorepo name the one Repository, each with its folder. Linking another team's Repository is allowed.
- **Several Repositories may have one URL**, such as one per team that wants its own. Lookups find all of them. To allow only one per URL, add a `ValidationRule` ([catalog-validation](../catalog-validation/README.md)).
- **The URL is the identity.** Its page, https and SSH forms are one repository, so a webhook's or a CI job's URL finds it whichever form it sends.
- **A rename or transfer is an edit of `url`.** The entity's name stays its id, so the links keep working.
- **A fork or mirror is its own Repository.**
- **`lifecycle: deprecated`** warns every entity that names it. **`archived`** marks one that no longer changes.

## Secrets

Credentials are named by where they are kept, `{store, key, property}`, and never written in the catalog. An entity with what looks like a secret anywhere in it is not loaded at all:

- a private key;
- a GitHub, GitLab or Slack token;
- an AWS access key;
- a password in a URL.

The problem names the field, never the value. If that happens, rotate the secret: it was in a file.

## What a change touches, in CI

`kigumi catalog affected` lists the entities a change touches, with their owners. Each file belongs to the deepest folder that holds it, as in a CODEOWNERS file.

```sh
# A pull request: what it changes since it left main.
kigumi catalog affected --base origin/main

# One build per component the change touches.
for dir in $(kigumi catalog affected --base origin/main --kind component --folders); do
  make -C "$dir" test
done

# Every changed file must be in some entity's folder: exit 3 otherwise.
kigumi catalog affected --base origin/main --fail-on-unowned
```

A CI job needs three things:

- **A token that can read the catalog.** `kigumi auth exchange` turns the job's own OIDC token into one for a ServiceAccount. Give that account `catalog.entity.read` on what it needs to see. A file held only by entities it can't read counts as unowned, so the gate fails closed.
- **The base commit.** A shallow clone needs it fetched: `git fetch --depth=50 origin main`.
- **The repository's URL,** taken from the `origin` remote. `--repository` names it otherwise.

Your own tools can make the same call, `lookupRepository` of [`catalog.v1`](../../kigumi/spec/capabilities/catalog.v1/openapi.yml):

```http
POST /api/_cap/catalog.v1/repositories/lookup

{"url": "git@github.com:acme/platform.git", "paths": ["services/receipts/main.go"]}
```

## Acting on repositories

kigumi does not clone, push or hold credentials. A tool that acts on a Repository reads it from the catalog, by `kigumi catalog affected`, the catalog API or its watch, and uses its own identity to fetch the credentials.

For example, a Workflow that deploys from a GitOps repository:

1. The Workflow's run gets the Repository's ref.
2. Its step reads the Repository's `credentials.write` from the catalog.
3. The step fetches the secret from Vault as the team's Kubernetes ServiceAccount `deployer`, in the team's namespace, never `default`. Vault's Kubernetes auth role is bound to that name and namespace.
4. It commits the change, and Argo CD rolls it out.

Each team's `deployer` can only fetch the secrets its Vault role allows, so a Workflow can't use another team's credentials.
