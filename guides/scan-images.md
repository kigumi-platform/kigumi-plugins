# Scan your images

New vulnerabilities are found in old images every day. So scan what runs each night, and not only what you build. This guide sets up one job that does it for every team.

You need the plugins [security](../security/README.md) and [scan-upload](../scan-upload/README.md), and one that knows [what is deployed](../deployment-source-argocd/README.md).

## How it works

1. The job asks kigumi which images run.
2. It scans each one with a scanner you choose.
3. It sends the results to kigumi, which tells the teams what to fix first.

Nobody keeps a list. A service is in it from its first deployment on.

## 1. Give the job an account

The job signs in as a service account. Add it to your catalog:

```yaml
apiVersion: kigumi/v1
kind: ServiceAccount
metadata: {name: image-scanner, description: Scans the images that run}
spec:
  type: ci
  owner: platform
```

Let it sign in [with its CI's own token](../auth-token/docs/ci-tokens.md), so that there is no secret to keep.

Then let it reach the two plugins, and do these two things:

```yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: image-scanner}
spec:
  rules:
    - effect: allow
      subjects: [serviceaccount:default/image-scanner]
      permissions: [security.image.read, scan-upload.image.create]
    - effect: allow
      subjects: [serviceaccount:default/image-scanner]
      permissions: [plugin.access]
      resources: {types: [plugin], refs: [security, scan-upload]}
```

It can send results for any image. So keep the job in a repository that only the platform's owners can change.

## 2. Add the job

Copy [`scan-images.yaml`](../scan-upload/examples/scan-images.yaml), and change the address of your kigumi. It is for GitHub Actions and Trivy. These are its steps, for any other CI:

```sh
curl --fail-with-body -H "Authorization: Bearer $TOKEN" "$KIGUMI/api/security/images?format=text" > images.txt
while read -r image; do
  trivy image --quiet --format cyclonedx --scanners vuln "$image" > scan.json
  curl --fail-with-body -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
    --data-binary @scan.json "$KIGUMI/api/scan-upload/scans?image=$image&sbom=true"
done < images.txt
```

The runner has to be able to pull from your registry.

With `sbom=true`, the file also tells which software is in the image. [End of life](end-of-life.md) then works too.

## 3. Check that it works

1. Run the job once by hand.
2. Open **Security** and the tab **Not scanned**. It has what is still missing, and why.
3. Open a service. Its **Security** card shows how many problems it has, and what to do first.

## Choose how often

A scan counts for 10 days. Each night is best, and each week is enough. If you scan less often, raise [`scanWithin`](../security/README.md#configuration).

When the job stops, teams hear about it: their services count as not scanned, and nothing looks safe by mistake.

## Scan in the build too

The nightly job finds problems in what runs. A scan in the build finds them before that. Add the same two commands after the push, with the digest of the new image. [This example](../scan-upload/examples/gitlab-ci.yml) does it in GitLab.

Don't fail every build for every problem. Teams then learn to ignore it. Let the due dates do the work, and fail only for what is critical and has a fix:

```sh
trivy image --exit-code 1 --severity CRITICAL --ignore-unfixed "$IMAGE"
```

## Code, secrets and settings

Images are one part. [This job](../scan-upload/examples/scan-code.yaml) scans a repository with Semgrep and Gitleaks. A problem in shared code counts only for the services whose folder it is in.
