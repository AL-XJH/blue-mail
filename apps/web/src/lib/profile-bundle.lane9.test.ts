// pnpm exec vite build --manifest && node --test src/lib/profile-bundle.lane9.test.ts
import assert from "node:assert/strict"
import { existsSync, readFileSync } from "node:fs"
import { resolve } from "node:path"
import { test } from "node:test"
import { gzipSync } from "node:zlib"
import type { Manifest } from "vite"

const outDir = resolve(process.env.TEST_WEB_DIST || "dist")
const manifestPath = resolve(outDir, ".vite/manifest.json")

test(
  "profile overview stays within its cold-load budget and expensive tabs stay deferred",
  { skip: !existsSync(manifestPath) && "run pnpm exec vite build --manifest first" },
  (t) => {
    const manifest: Manifest = JSON.parse(readFileSync(manifestPath, "utf8"))
    const sizes = new Map<string, number>()
    const size = (file: string) => {
      const cached = sizes.get(file)
      if (cached !== undefined) return cached
      const bytes = gzipSync(readFileSync(resolve(outDir, file)), { level: 9 }).length
      sizes.set(file, bytes)
      return bytes
    }
    const load = (
      loaded: ReadonlySet<string>,
      label: string,
      budget: { bytes: number; files: number },
      ...roots: string[]
    ) => {
      let bytes = 0
      const added = new Set<string>()
      const add = (file: string) => {
        if (loaded.has(file) || added.has(file)) return
        added.add(file)
        bytes += size(file)
      }
      const visit = (key: string) => {
        const chunk = manifest[key]
        assert.ok(chunk, "missing Vite chunk " + key)
        if (loaded.has(chunk.file) || added.has(chunk.file)) return
        add(chunk.file)
        chunk.css?.forEach(add)
        chunk.imports?.forEach(visit)
      }
      roots.forEach(visit)
      t.diagnostic(label + " added " + added.size + " JS/CSS assets, " + bytes + " gzip bytes")
      assert.ok(added.size <= budget.files, label + " exceeded its asset count budget")
      assert.ok(bytes <= budget.bytes, label + " exceeded its gzip budget")
      return new Set([...loaded, ...added])
    }

    const profile = "src/pages/profile.tsx"
    // Leave room for modest growth while catching another section's worth of assets.
    const coldProfile = load(
      new Set(),
      "cold account profile",
      { bytes: 305_000, files: 58 },
      "index.html",
      "src/components/global-effects.tsx",
      "src/components/auth-router-layout.tsx",
      profile,
      "src/components/profile-overview.tsx"
    )

    const deferredSections = [
      ["API tokens", "profile-api-tokens-tab", { bytes: 12_000, files: 8 }],
      ["mailbox rules", "profile-rules-tab", { bytes: 18_000, files: 12 }],
      ["statistics", "profile-stats-panel", { bytes: 8_000, files: 10 }],
      ["contacts", "profile-contacts-tab", { bytes: 13_000, files: 11 }],
    ] as const
    for (const [label, name, budget] of deferredSections) {
      const key = "src/components/" + name + ".tsx"
      assert.ok(manifest[profile].dynamicImports?.includes(key), name + " must remain lazy")
      assert.ok(manifest[key], "missing Vite chunk " + key)
      assert.ok(!coldProfile.has(manifest[key].file), name + " was included in the cold profile")
      load(coldProfile, label + " tab", budget, key)
    }
  }
)
