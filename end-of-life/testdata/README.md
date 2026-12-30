# Test data

- **`dates.json.gz`:** 68 products from [endoflife.date](https://endoflife.date), as `https://endoflife.date/api/v1/products/full` answered on 30 December 2026.
- **`want.json`:** what the plugin finds in the real images of [`sdk/go/sbom/testdata`](../../sdk/go/sbom/testdata/README.md), with how each stands on that day. After a change to `rules.yaml` or the matching, run `go test . -run TestRealImages -update` and look at each line that changed.

The dates are under the [MIT License](LICENSE-endoflife.date) of endoflife.date.
