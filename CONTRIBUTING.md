# Contributing to kigumi-plugins

Issues and pull requests are welcome. Found a security problem? Report it [privately](SECURITY.md) instead.

## Before you start

- **A bug:** open an issue with the plugin's name, the steps that show it and what you expected.
- **A small fix:** open a pull request.
- **A new plugin, or a large change:** open an issue first, so we agree on the design before you write it.

A plugin doesn't have to live here. Yours can have its own repository and work the same way.

## Set up

You need Go, in the version the plugin's `go.mod` names, and `make`. Check out both repositories next to each other:

```text
kigumi/
kigumi-plugins/
```

Then start the demo to try a change by hand:

```sh
make demo     # every plugin with sample data, http://127.0.0.1:8080
```

It builds kigumi from `../kigumi`. The [demo's page](examples/demo/README.md) lists the users you can sign in as.

## Make a change

1. Make a branch.
2. Change the code, and add a test that fails without your change.
3. Update the plugin's README. It describes every option and metric, and the tests check that.
4. Look at changed pages in a browser, in the light and the dark theme.
5. Add a note for the changelog, if people will notice the change. [Notes for the changelog](changes/README.md) shows how.
6. Run the checks:

```sh
make test     # formatting, docs and every plugin's tests
make smoke    # runs the demo and uses every plugin
make scan     # known vulnerabilities, secrets and insecure code; needs podman or docker
```

`make smoke` uses the [same ports](examples/demo/README.md#services-and-ports) as the demo, so stop the demo first.

Before you push, run what CI runs:

```sh
make ci                      # every job
make ci JOBS="smoke scan"    # some of them, by their id in .github/workflows/ci.yml
```

It takes the jobs from CI's own file. Each one runs in a new clone, with your uncommitted changes and no data from earlier runs. It needs podman or docker, jq, Node.js and Helm.

To work on one plugin, run `make test` in its directory. The file `AGENTS.md` has the layout, the generated files and the rules a change follows.

## Commit

Start the message with a sentence that says what changes. Leave a blank line, then write the reason. Sign your commits: [GitHub's guide](https://docs.github.com/en/authentication/managing-commit-signature-verification) shows how.

If a change needs both repositories, open a pull request in each and link them. The one in kigumi is merged first.

## Release

For maintainers. Both changelogs are written first, with `make changelog`. Release kigumi, then run `make release` with the same version here. kigumi's [contributing guide](https://kigumi.sadman.xyz/kigumi) has the steps.

## License

The plugins use the [Apache License 2.0](LICENSE). What you contribute is under the same license. Bundled third-party files keep their own.
