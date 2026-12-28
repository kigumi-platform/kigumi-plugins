# Notes for the changelog

Each change people notice adds a file here, with any name. The next release moves the files into [the changelog](../CHANGELOG.md).

```markdown
### Fixed

- **catalog:** search finds names with a dash again.
```

Use one or more of these headings:

| Heading | For |
|---|---|
| `### Action needed` | What someone has to do when they upgrade |
| `### Added` | Something new |
| `### Changed` | Something that works differently |
| `### Fixed` | A bug that is gone |
| `### Security` | A vulnerability that is gone |

Write for the people who run or use kigumi: what is different for them, not what changed in the code. Links are paths from this folder, such as `../README.md`.

If nobody would notice your change, put the line `Changelog: none` in the commit message instead. Tests, docs, examples and CI need neither.
