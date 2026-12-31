### Action needed

- **scan-upload:** the new name of software-source-upload, as it also takes scans. Change the plugin's `name` and `run` in `kigumi.yml`, the address in your CI, and `software-source-upload` in your policies and token scopes. The SBOMs that were sent are not carried over: send them again. To keep everything as it is, change only `run` to `./scan-upload/bin/scan-upload` and leave the name. The metrics are named `scan_upload_*` either way, and have a new label, `type`.

### Added

- **scan-upload:** takes what your security scanners found in images, code and services, as CycloneDX or SARIF, from CI or uploaded by hand. Secrets and code that a file quotes are never kept. See [its README](../scan-upload/README.md).
