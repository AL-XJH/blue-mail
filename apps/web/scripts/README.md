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

## Precompressing static assets

The [all-in-one build](../../../deploy/all-in-one/Dockerfile) runs [precompress.sh](./precompress.sh) automatically. To reproduce the step locally after installing dependencies, run the following from the repository root.

```bash
pnpm --dir apps/web run build
sh apps/web/scripts/precompress.sh apps/web/dist
```

The script requires a nonempty `index.html`. It keeps the originals and writes `.gz` copies with `gzip -9 -n` for `.js`, `.css`, `.html`, `.svg`, `.json` and `.txt` files larger than 512 bytes. It removes stale copies when a matching file shrinks to 512 bytes or less.
