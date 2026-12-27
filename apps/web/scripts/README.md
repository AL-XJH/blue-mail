# apps/web/scripts

Web helper scripts and focused regression tests live here.

- `check-shadcn.mjs` runs with `pnpm --dir apps/web run check:shadcn` and enforces shared UI primitive rules.
- `api-request.test.mjs` checks request cancellation, timeout classification, and bounded `Retry-After` handling.
- `query-cache.test.mjs` checks that writes supersede stale and in-flight React Query reads.
- `semver.test.mjs` checks release and prerelease version ordering.

Run the focused regression tests from the repository root with `pnpm --dir apps/web exec node --test ./scripts/api-request.test.mjs ./scripts/query-cache.test.mjs ./scripts/semver.test.mjs`, or from `apps/web` with `node --test scripts/*.test.mjs`.
