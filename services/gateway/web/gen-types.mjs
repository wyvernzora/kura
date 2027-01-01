// Writes src/api/gen/<name>/types.gen.ts from the OpenAPI document on stdin.
import { text } from 'node:stream/consumers';
import { createClient } from '@hey-api/openapi-ts';

const name = ['library', 'releases'].find((known) => known === process.argv[2]);
if (!name) throw new Error('usage: gen-types.mjs library|releases');

// Do not add an openapi-ts.config.* file here: createClient merges it in, and
// has no option to ignore it.
await createClient({
  input: JSON.parse(await text(process.stdin)),
  // createClient empties this directory first.
  output: { path: `src/api/gen/${name}`, entryFile: false },
  plugins: [{ name: '@hey-api/typescript', case: 'preserve' }],
  interactive: false,
  logs: { level: 'silent', file: false },
});
