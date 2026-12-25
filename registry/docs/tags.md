# Tags

The [registry plugin](../README.md) shows an image's tags in the catalog:

- **The Tags tab,** on a `Repository` of `type: oci`.
- **The Images tab,** on an entity with such Repositories in `spec.repositories`, such as a component with an image and a Helm chart. It looks at the first 5 Repositories.

## Show them

1. Configure the registry in `kigumi.yml`, and [give the plugin read access](#give-the-plugin-read-access). Public repositories need no credential.
2. Grant people `registry.tag.read` on the Repositories. Without it, they don't see the tabs.

> [!NOTE]
> The credential is the plugin's, and everyone who opens the tabs shares it. So kigumi's permissions decide who sees what, not the registry's. Give the credential read access only.

## What a tag shows

| Kind | What it is | Also shown |
|---|---|---|
| Image | An image for one platform | Platform, size and build time |
| Multi-platform | An index of images | Platforms, and the size and time of one of them |
| Helm chart | A chart from `helm push` | Name, version and app version |
| Artifact | Anything else, such as a WebAssembly module or a policy bundle | Artifact type |

- **Order:** versions first, newest at the top, then the rest by name.
- **Signed images:** what cosign stores beside an image (`sha256-<hex>.sig`, `.att`, `.sbom`) isn't listed. The tag is marked signed, attested or SBOM instead.
- **Limits:** the first 1000 tags of a repository are read.
- **New tags** show within a minute, or at once if the registry's webhook is set up.
- **The copy buttons** give `host/path:tag` or `host/path@sha256:...`.

## Give the plugin read access

Set `read` on the registry. It takes a `source`, and a block with that source's name:

```yaml
registries:
  - id: harbor
    type: harbor
    host: harbor.example.com
    read:
      source: token
      token:
        file: harbor-read      # in secretsDir
        username: robot$kigumi
```

| Type | `token.file` has | `token.username` |
|---|---|---|
| `harbor` | A robot account's secret, with pull on the projects | The robot account, `robot$name` |
| `ghcr` | A personal access token or app token with `read:packages` | The token's user |
| `dockerhub` | A read-only personal access token | The Docker Hub user |
| `quay` | A robot account's token | The robot account, `org+name` |
| `acr` | A token or service principal password with pull | Its name |
| `artifactory` | An access token or identity token | The user |
| `distribution` | The password its token service takes | The user |

The plugin gets a pull token for each repository with it, as `docker pull` does.

## Amazon ECR

ECR takes `source: aws` instead. Without it, the tabs of an ECR registry stay hidden.

```yaml
registries:
  - id: prod
    type: ecr
    host: 123456789012.dkr.ecr.eu-west-1.amazonaws.com
    read:
      source: aws
      aws:
        roleArn: arn:aws:iam::123456789012:role/kigumi-registry-read   # optional
```

**Credentials** come from where the AWS SDK looks: IRSA or EKS Pod Identity on Kubernetes, an ECS task role, an instance profile, or the environment.

**For a registry in another account,** set `aws.roleArn` to a role there, and `aws.externalId` if its trust policy asks for one. CloudTrail shows the session as `kigumi-registry-<id>`.

**FIPS endpoints and proxies** come from the environment, such as `AWS_USE_FIPS_ENDPOINT` and `HTTPS_PROXY`.

The identity needs the managed policy `AmazonEC2ContainerRegistryReadOnly`, or this one:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    { "Effect": "Allow", "Action": "ecr:GetAuthorizationToken", "Resource": "*" },
    { "Effect": "Allow",
      "Action": ["ecr:ListImages", "ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer"],
      "Resource": "arn:aws:ecr:eu-west-1:123456789012:repository/*" }
  ]
}
```
