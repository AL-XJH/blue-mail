// Run against a web build with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { MailboxShare } from "./api-types"

const cases = [
  ["active", "生效中", ["查看审计", "编辑共享", "撤销共享"]],
  ["expiring", "即将到期", ["查看审计", "编辑共享", "撤销共享"]],
  ["expired", "已过期", ["查看审计", "续期或恢复", "撤销共享"]],
  ["revoked", "已撤销", ["查看审计", "续期或恢复"]],
  ["left", "对方已退出", ["查看审计", "续期或恢复"]],
] as const
const owner = {
  id: "owner",
  displayName: "Owner",
  email: "owner@example.test",
  role: "user",
  permissions: ["mail.access", "mail.messages.read"],
}
const box = {
  id: "work",
  address: "operations".repeat(5) + "@example.test",
  access: "owner",
  status: "active",
}
const yesterday = new Date(Date.now() - 86400000).toISOString()
const tomorrow = new Date(Date.now() + 86400000).toISOString()
const shares: MailboxShare[] = cases.map(([status]) => ({
  id: status,
  status,
  mailboxId: box.id,
  mailboxAddress: box.address,
  ownerUserId: owner.id,
  ownerName: owner.displayName,
  ownerEmail: owner.email,
  sharedWithUserId: status,
  sharedWithName: status,
  sharedWithEmail: status + "@example.test",
  scope: "all",
  folderIds: [],
  folderNames: [],
  labelIds: [],
  labelNames: [],
  includeStarred: false,
  allowAttachments: false,
  version: 1,
  createdAt: "2026-01-01T00:00:00Z",
  expiresAt: status === "expiring" ? tomorrow : status === "expired" ? yesterday : undefined,
  revokedAt: status === "revoked" ? yesterday : undefined,
  leftAt: status === "left" ? yesterday : undefined,
}))

// Measure each status relative to its own card, even after the grid reflows.
function inspect(badge: HTMLElement) {
  let card = badge.parentElement!
  while (!card.querySelector("button")) card = card.parentElement!
  const area = card.getBoundingClientRect()
  const rect = badge.getBoundingClientRect()
  const style = getComputedStyle(badge)
  const indicator = badge.querySelector<HTMLElement>('[aria-hidden="true"]')!
  const dot = indicator.getBoundingClientRect()
  const indicatorStyle = getComputedStyle(indicator)
  const controls = Array.from(card.querySelectorAll("button"), (button) => {
    const box = button.getBoundingClientRect()
    const icon = button.querySelector("svg")!.getBoundingClientRect()
    return {
      name: button.title,
      left: box.left,
      right: box.right,
      top: box.top,
      size: Math.min(box.width, box.height),
      centered:
        icon.width > 0 &&
        Math.abs(icon.x + icon.width / 2 - box.x - box.width / 2) <= 1 &&
        Math.abs(icon.y + icon.height / 2 - box.y - box.height / 2) <= 1,
    }
  })
  const address = card.querySelector<HTMLElement>("[title]:not(button)")!
  const text = address.firstElementChild as HTMLElement
  return {
    scheme: style.colorScheme,
    color: style.color,
    left: area.left,
    top: area.top,
    right: area.right,
    badgeRight: rect.right,
    badgeHeight: rect.height,
    controls,
    inside:
      rect.left >= area.left &&
      rect.bottom <= area.bottom &&
      rect.top >= area.top &&
      rect.right <= area.right,
    clipped: badge.scrollWidth > badge.clientWidth || badge.scrollHeight > badge.clientHeight,
    dotAligned:
      dot.width > 0 &&
      dot.width === dot.height &&
      dot.left > rect.left &&
      dot.right < rect.right &&
      Math.abs(dot.top + dot.height / 2 - rect.top - rect.height / 2) <= 1,
    dotColored: indicatorStyle.backgroundColor === style.color,
    title: address.title,
    ellipsis:
      text.scrollWidth > text.clientWidth &&
      getComputedStyle(text).textOverflow === "ellipsis" &&
      getComputedStyle(text).overflowX === "hidden",
  }
}

test(
  "mailbox share badges keep status cues and the correct icon actions when columns collapse",
  {
    skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests",
  },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const responses = new Map<string, unknown>([
      ["/me", { user: owner, preferences: {} }],
      ["/public/settings", { siteTitle: "Blue Mail" }],
      ["/mail/mailboxes?owned=1", { items: [box] }],
      ["/me/mailbox-shares", { items: shares }],
      ["/me/mailbox-shares/received", { items: [] }],
      ["/me/notifications", { items: [], unreadCount: 0 }],
    ])
    const server = await preview({
      configFile: false,
      preview: { host: "127.0.0.1", port: 0 },
      plugins: [
        {
          name: "share-status-layout",
          configurePreviewServer(server) {
            server.middlewares.use("/api", (req, res) => {
              const item = req.method === "GET" && responses.get(req.url!)
              res
                .writeHead(item ? 200 : 404, { "Content-Type": "application/json" })
                .end(JSON.stringify(item || {}))
            })
          },
        },
      ],
    })
    t.after(() => server.close())
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(() => browser.close())
    const page = await browser.newPage({
      viewport: { width: 1440, height: 900 },
      reducedMotion: "reduce",
    })
    page.setDefaultTimeout(8000)
    await page.addInitScript(() => localStorage.setItem("blue-mail:theme", "dark"))
    await page.goto(new URL("profile?tab=sharing", server.resolvedUrls!.local[0]).href)
    const badge = (label: string) => page.getByText(label, { exact: true })
    for (const width of [1440, 375]) {
      await page.setViewportSize({ width, height: 900 })
      await badge("生效中").waitFor()
      const cards: ReturnType<typeof inspect>[] = await Promise.all(
        cases.map(([, label]) => badge(label).evaluate(inspect))
      )
      for (const [i, card] of cards.entries()) {
        const [, label, actions] = cases[i]
        assert.equal(card.scheme, "dark")
        assert.ok(card.left >= 0 && card.right <= width && card.inside && !card.clipped, label)
        assert.ok(card.dotAligned && card.dotColored, label)
        assert.equal(card.badgeHeight, cards[0].badgeHeight)
        assert.equal(card.title, box.address)
        assert.ok(card.ellipsis, label)
        assert.deepEqual(
          card.controls.map((control) => control.name),
          actions
        )
        let edge = card.badgeRight
        for (const button of card.controls) {
          assert.ok(
            button.left > edge &&
              button.right <= card.right &&
              button.centered &&
              button.size >= 32,
            label
          )
          assert.equal(button.top, card.controls[0].top)
          edge = button.right
        }
      }
      // Expired and revoked may share a danger color. Both must remain distinct
      // from active, expiring and voluntarily left grants.
      const otherTones = new Set([cards[0].color, cards[1].color, cards[4].color])
      assert.equal(otherTones.size, 3)
      assert.ok(!otherTones.has(cards[2].color) && !otherTones.has(cards[3].color))
      if (width === 1440) {
        assert.ok(cards[0].right < cards[1].left && cards[0].top === cards[1].top)
      } else {
        for (let i = 1; i < cards.length; i++)
          assert.ok(cards[i].left === cards[0].left && cards[i].top > cards[i - 1].top)
      }
    }
    await page.getByRole("button", { name: "共享给我", exact: true }).click()
    const empty = badge("暂无共享记录")
    await empty.waitFor()
    assert.equal(await page.getByRole("button", { name: "查看审计" }).count(), 0)
    assert.ok(
      await empty.evaluate((el: HTMLElement) => {
        const text = el.getBoundingClientRect()
        const icon = el.parentElement!.querySelector("svg")!.getBoundingClientRect()
        return (
          icon.width > 0 &&
          icon.bottom < text.top &&
          Math.abs(icon.x + icon.width / 2 - text.x - text.width / 2) <= 1
        )
      })
    )
    await page.getByRole("button", { name: "我发起的", exact: true }).click()
    await badge("对方已退出").waitFor()
    assert.equal(await empty.count(), 0)
    assert.equal(await page.getByRole("button", { name: "查看审计" }).count(), cases.length)
  }
)
