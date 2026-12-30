### Added

- **registry:** tells other plugins what software an image contains, from the SBOM its registry keeps. It also finds the digest of a tag. See [Software in images](../registry/docs/software.md).
- **deployment-source-argocd:** what is live has its images.
- **deployment-source-workflows:** `spec.deployment.image` names the form field with the image, which then shows on the deployment.
- **Go SDK:** `software`, `sbom` and `imageref` help a plugin tell what software runs. See [Provide a capability or a page](../sdk/docs/providing.md#software).
