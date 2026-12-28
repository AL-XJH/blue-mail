// pnpm exec vite build --manifest && node --test src/lib/mail-bundle.lane9.test.ts
import assert from "node:assert/strict"
import { existsSync, readFileSync } from "node:fs"
import { test } from "node:test"
import { gzipSync } from "node:zlib"
import type { Manifest } from "vite"

const dist = new URL("../../dist/", import.meta.url)
const manifest = new URL(".vite/manifest.json", dist)

test(
  "desktop mailbox and deferred reader, composer and delivery assets stay within budget",
  {
    skip: !existsSync(manifest) && "run pnpm exec vite build --manifest first",
  },
  (t) => {
    const chunks: Manifest = JSON.parse(readFileSync(manifest, "utf8"))
    const sizes = new Map<string, number>()
    function size(file: string) {
      const known = sizes.get(file)
      if (known !== undefined) return known
      const bytes = gzipSync(readFileSync(new URL(file, dist)), { level: 9 }).length
      sizes.set(file, bytes)
      return bytes
    }

    // Follow only static imports, including shared CSS. Count each emitted file
    // once per path through the UI, even when several parents import it.
    function load(cached: ReadonlySet<string>, name: string, budget: number, ...roots: string[]) {
      const files = new Set(cached)
      let bytes = 0
      function add(file: string) {
        if (files.has(file)) return
        files.add(file)
        bytes += size(file)
      }
      function visit(key: string) {
        const chunk = chunks[key]
        assert.ok(chunk, "missing Vite chunk: " + key)
        if (files.has(chunk.file)) return
        add(chunk.file)
        chunk.css?.forEach(add)
        chunk.imports?.forEach(visit)
      }
      roots.forEach(visit)
      t.diagnostic(
        name + ": " + (files.size - cached.size) + " new files, " + bytes + " gzip bytes"
      )
      assert.ok(bytes <= budget, name + " needs " + bytes + " gzip bytes, budget " + budget)
      return files
    }
    function deferred(parent: string, name: string, loaded: ReadonlySet<string>) {
      const key = "src/components/" + name + ".tsx"
      assert.ok(
        chunks[parent].dynamicImports?.includes(key),
        name + " must remain a dynamic import"
      )
      assert.ok(!loaded.has(chunks[key].file), name + " already shipped via a static import")
      return key
    }

    // Rounded ceilings leave room for small edits while catching a large new dependency.
    const mail = "src/pages/mail.tsx"
    const inbox = load(
      new Set(),
      "cold desktop inbox",
      340_000,
      "index.html",
      "src/components/global-effects.tsx",
      "src/components/auth-router-layout.tsx",
      mail,
      "src/components/mail-desktop.tsx"
    )
    assert.ok(inbox.size <= 65, "excessive desktop mailbox request count: " + inbox.size)
    const detail = deferred(mail, "mail-detail", inbox)
    const reader = load(inbox, "open message", 36_000, detail)
    load(reader, "attachments", 14_000, deferred(detail, "mail-attachment", reader))
    const compose = deferred(mail, "mail-compose-dialog", inbox)
    const dialog = load(inbox, "compose dialog", 51_000, compose)
    const body = deferred(compose, "mail-body-composer", dialog)
    const editor = load(dialog, "rich text editor", 155_000, body)
    load(editor, "formatting", 5_000, deferred(body, "mail-composer-format", editor))
    load(editor, "scheduling", 4_000, deferred(body, "mail-composer-schedule", editor))
    load(inbox, "delivery tasks", 10_000, deferred(mail, "mail-send-tasks", inbox))
  }
)
