// Builds ../web/telemetry.js from src/telemetry.js and the packages
// package-lock.json pins: one minified ES module, no source map, its
// header naming each bundled package's version and the hash of what it was
// built from, which telemetry_test.go checks against the sources. Run with `make
// telemetry` in ui-shell after changing src/ or a version.

import { build } from "esbuild";
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";

const lock = JSON.parse(readFileSync(new URL("package-lock.json", import.meta.url)));
const result = await build({
  entryPoints: [new URL("src/telemetry.js", import.meta.url).pathname],
  bundle: true,
  format: "esm",
  platform: "browser",
  target: "es2022",
  minify: true,
  legalComments: "none",
  metafile: true,
  write: false,
});

// The packages whose code is in the bundle.
const used = new Set();
for (const input of Object.keys(result.metafile.inputs)) {
  const m = input.match(/node_modules\/((?:@[^/]+\/)?[^/]+)\//);
  if (m) used.add(m[1]);
}
const lines = [...used].sort().map((name) => {
  const p = lock.packages["node_modules/" + name];
  if (!p) throw new Error(`${name} is not in package-lock.json`);
  if (p.license !== "Apache-2.0") throw new Error(`${name}@${p.version} is ${p.license}, not Apache-2.0: LICENSE-telemetry covers Apache-2.0 only`);
  return `//   ${name}@${p.version}`;
});
// What the bundle was built from, so a test can tell it is stale.
const source = createHash("sha256")
  .update(readFileSync(new URL("src/telemetry.js", import.meta.url)))
  .update(readFileSync(new URL("package-lock.json", import.meta.url)))
  .digest("hex");
const header = [
  "// Built by ui-shell/telemetry/build.mjs from src/telemetry.js; do not edit.",
  `// Source sha256: ${source} (src/telemetry.js, then package-lock.json)`,
  "// Bundled packages, all Apache-2.0, as LICENSE-telemetry beside this file says:",
  ...lines,
  "",
].join("\n");
writeFileSync(new URL("../web/telemetry.js", import.meta.url), header + result.outputFiles[0].text);
console.log(`web/telemetry.js: ${result.outputFiles[0].contents.length} bytes, ${used.size} packages`);
