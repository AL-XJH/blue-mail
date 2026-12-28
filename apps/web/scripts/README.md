# apps/web/scripts

Run these commands from the repository root. The [release workflow](../../../.github/workflows/docker.yml) uses Node 26 and pnpm 12.29.0.

```bash
pnpm install --frozen-lockfile --filter blue-mail-web...
pnpm --dir apps/web run check:shadcn
(cd apps/web && node --test scripts/*.test.mjs)
```

[check-shadcn.mjs](./check-shadcn.mjs) checks business TSX and JSX against the [UI rules](../SHADCN_RULES.md). The broader `pnpm --dir apps/web run check` also runs ESLint, Prettier, TypeScript and Vite. Run the Node tests separately.

## Regression tests

- Requests and state — `api-request` covers cancellation, timeouts, `Retry-After` and session handling. `query-cache` checks that stale reads cannot overwrite newer writes.
- Access and navigation — `api-token-snapshot`, `api-token-status`, `permission-quota` and `safe-redirect` cover concurrent scope edits, expiry, explicit zero quotas and redirect targets.
- Mail and contacts — `contact-vcard`, `external-folder-changes`, `rule-size`, `sender-rule-change`, `signature-copy`, `text-matcher` and `verification-code` cover parsing, changes and matching.
- Versions — `semver` checks release and prerelease ordering.

To run one file, use `(cd apps/web && node --test scripts/api-request.test.mjs)`.

### Component interactions

The DOM tests mount the real React components, including Radix dialogs. Install the test-only DOM implementation in a temporary directory to keep it outside the workspace lockfile.

```bash
dom_deps=$(mktemp -d)
npm install --prefix "$dom_deps" --ignore-scripts --no-audit --no-fund jsdom@26.1.0
(cd apps/web && NODE_PATH="$dom_deps/node_modules" node --test scripts/dom/*.test.mjs)
```

### Production module graph

After a production build, run `node --experimental-vm-modules apps/web/scripts/check-bundle.mjs` with Node 26. The check links the emitted JavaScript modules, verifies the framework cache boundary and deferred routes, and reports the number and combined gzip size of static imports per entry. The numbers exclude dynamic imports, CSS and public assets.

## Precompressing static assets

The [all-in-one build](../../../deploy/all-in-one/Dockerfile) runs [precompress.sh](./precompress.sh) automatically. To reproduce the step locally after installing dependencies, run the following from the repository root.

```bash
pnpm --dir apps/web run build
sh apps/web/scripts/precompress.sh apps/web/dist
```

The script requires a nonempty `index.html`. It keeps the originals and writes `.gz` copies with `gzip -9 -n` for `.js`, `.css`, `.html`, `.svg`, `.json` and `.txt` files larger than 512 bytes. It removes stale copies when a matching file shrinks to 512 bytes or less.
