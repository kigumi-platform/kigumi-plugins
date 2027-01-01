# Files of real scanners

Made on 31 December 2026 from the image `node:20-bookworm-slim`, and from three small files with made-up secrets:

| File | Tool |
|---|---|
| `trivy.cdx`, `trivy.sarif`, `trivy-fs.sarif` | Trivy 0.77.0 |
| `grype.cdx`, `grype.sarif` | Grype 0.124.0 |
| `semgrep.sarif` | Semgrep 1.189.0 |
| `gosec.sarif` | gosec, development version |
| `gitleaks.sarif` | Gitleaks |

They have fewer results than the tools wrote, to be small, and no mail addresses. What is left is as it was.

The files of Gitleaks and Trivy quote the made-up secrets, or the lines they are in. No test may find a part of them in what `Read` answers.
