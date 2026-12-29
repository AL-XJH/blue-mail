import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

const { BackupRunNowButton } = await import("@/components/backup-run-now-button")
const { backupApi } = await import("@/lib/backup-api")
const { BackupRestoreDialog } = await import("@/components/backup-restore-dialog")
const { BackupDiscoveryResults } = await import("@/components/backup-discovery-results")
after(() => window.close())

const destination = { id: "primary", type: "drive", name: "Example", credentialsSet: true }
const recipient = "password:fixture"
const job = {
  kind: "snapshot",
  id: "bkj_" + "1".repeat(32),
  status: "queued",
  recipient,
  artifact: { id: "archive", sha256: "a".repeat(64), bytes: 100 },
  locations: [destination],
  destinationNames: [destination.name],
  results: [],
  createdAt: "2026-01-01T00:00:00Z",
  cancelRequested: false,
}
const invalid = { name: "ApiError", status: 0 }
function renderPanel(t, staleTime = 60000) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime, refetchOnWindowFocus: false } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(backupApi, "backupCapabilities", async () => ({
    onlineBackupAvailable: true,
    discoveryAvailable: true,
    recipient,
  }))
  return {
    client,
    render: async (component, props) => {
      await act(async () =>
        root.render(
          h(
            QueryClientProvider,
            { client },
            h(component, { userId: "user", revision: "revision", ...props })
          )
        )
      )
      await act(async () => delay(20))
    },
  }
}

test("ambiguous snapshot responses retain the original request ID until the correct job is confirmed", async (t) => {
  const { render } = renderPanel(t)
  const created = t.mock.fn()
  let reply
  const ids = new Set()
  t.mock.method(globalThis, "fetch", async (_path, init) => {
    ids.add(JSON.parse(init.body).requestId)
    return reply ? Response.json(reply) : new Response(null, { status: 204 })
  })
  await render(BackupRunNowButton, { destination, editable: true, onCreated: created })
  for (reply of [
    undefined,
    {},
    { ...job, kind: "upload" },
    { ...job, recipient: "other" },
    { ...job, locations: [{ id: "other" }] },
  ]) {
    await click(button("立即执行"))
    await act(async () => delay(15))
    assert.equal(created.mock.callCount(), 0)
    assert.ok(document.querySelector("[role=alert]"))
  }
  reply = job
  await click(button("立即执行"))
  assert.equal(ids.size, 1)
  assert.deepEqual(created.mock.calls[0].arguments[0], job)
})

test("backup admission and detail responses must match the selected source and destinations", async (t) => {
  let reply
  t.mock.method(globalThis, "fetch", async () => Response.json(reply))
  const discovery = {
    ...job,
    kind: "discover",
    discovery: { sourceFolderId: "folder", ready: false },
  }
  const sourceJobId = "bkj_" + "2".repeat(32)
  const restore = {
    ...job,
    kind: "restore",
    restore: {
      sourceJobId,
      destinationId: destination.id,
      discoveryEntryId: "entry",
      ready: false,
    },
  }
  const upload = {
    ...job,
    kind: "upload",
    locations: [destination, { id: "other" }],
    destinationNames: ["Example", "Other"],
  }
  for (const [submit, expected, incorrect] of [
    [() => backupApi.backupUploadJob(job.id), job, { id: sourceJobId }],
    [() => backupApi.resumeBackupUpload(job.id, "rev"), job, { id: sourceJobId }],
    [
      () =>
        backupApi.createBackupUpload({
          artifactId: "archive",
          destinationIds: ["other", destination.id],
        }),
      upload,
      { artifact: { id: "different" } },
    ],
    [
      () =>
        backupApi.createBackupUpload({
          artifactId: "archive",
          destinationIds: ["other", destination.id],
        }),
      upload,
      { locations: [destination, destination] },
    ],
    [
      () => backupApi.createBackupDiscovery({ destinationId: destination.id, sourceFolderId: "folder" }),
      discovery,
      { discovery: { sourceFolderId: "another" } },
    ],
    [
      () => backupApi.createBackupRestore({ ...restore.restore, expectedSHA256: job.artifact.sha256 }),
      restore,
      { restore: { ...restore.restore, discoveryEntryId: "other" } },
    ],
    [
      () => backupApi.createBackupRestore({ ...restore.restore, expectedSHA256: job.artifact.sha256 }),
      restore,
      { artifact: { ...job.artifact, sha256: "b".repeat(64) } },
    ],
  ]) {
    for (const patch of [
      incorrect,
      { id: "" },
      { artifact: null },
      { locations: null },
      { results: null },
      { status: "unknown" },
    ]) {
      reply = { ...expected, ...patch }
      await assert.rejects(submit(), invalid)
    }
    reply = expected
    assert.deepEqual(await submit(), expected)
  }
  reply = discovery
  assert.deepEqual(await backupApi.createBackupDiscovery({ destinationId: destination.id }), discovery)
})

const { BackupUploadPanel } = await import("@/components/backup-upload-panel")
const finished = {
  ...job,
  status: "succeeded",
  results: [{ destination_id: destination.id, state: "succeeded", object_key: "archive-one" }],
}
const listKey = ["admin", "backup-jobs", "user", ""]
const uploadProps = { destinations: [destination], canUpload: true }
const openDelete = () => click(document.querySelector('button[aria-label^="删除备份任务"]'))
test("backup deletion cannot follow a changed page or a replaced remote object with the same count", async (t) => {
  const { client, render } = renderPanel(t)
  const page = { items: [finished], nextCursor: "" }
  const reads = t.mock.method(backupApi, "backupUploadJobs", async () => page)
  const remove = t.mock.method(backupApi, "deleteBackupUpload", async () => ({ ok: true }))
  const detail = t.mock.method(backupApi, "backupUploadJob", async () => ({
    ...finished,
    results: [{ ...finished.results[0], object_key: "archive-two" }],
  }))
  await render(BackupUploadPanel, uploadProps)
  await openDelete()
  await act(async () => {
    client.setQueryData(listKey, { items: [{ ...finished, resumeCount: 1 }] })
    await delay(15)
  })
  assert.ok(button("删除备份").disabled)
  await click(button("取消"))
  await act(async () => {
    client.setQueryData(listKey, page)
    await delay(15)
  })
  await openDelete()
  await click(button("删除备份"))
  assert.equal(detail.mock.callCount(), 1)
  assert.equal(remove.mock.callCount(), 0)
  assert.ok(reads.mock.callCount() > 1)
  assert.match(document.querySelector("[role=alert]").textContent, /备份任务已变化/)
  detail.mock.mockImplementation(async () => finished)
  await openDelete()
  const confirm = button("删除备份")
  await act(async () => {
    confirm.click()
    confirm.click()
  })
  assert.equal(remove.mock.callCount(), 1)
})

test("closing the panel during a deletion check never starts a delayed DELETE", async (t) => {
  const { render } = renderPanel(t)
  const response = Promise.withResolvers()
  t.mock.method(backupApi, "backupUploadJobs", async () => ({ items: [finished], nextCursor: "" }))
  const detail = t.mock.method(backupApi, "backupUploadJob", () => response.promise)
  const remove = t.mock.method(backupApi, "deleteBackupUpload", async () => ({ ok: true }))
  await render(BackupUploadPanel, uploadProps)
  await openDelete()
  await click(button("删除备份"))
  await render(() => null, {})
  assert.ok(detail.mock.calls[0].arguments[1].aborted)
  await act(async () => response.resolve(finished))
  assert.equal(remove.mock.callCount(), 0)
})

const { BackupDiscoveryPanel } = await import("@/components/backup-discovery-panel")
test("a removed or reauthorized Drive cannot donate the discovery folder to another account", async (t) => {
  const { render } = renderPanel(t)
  const other = { ...destination, id: "secondary", name: "Secondary" }
  const props = { destinations: [destination, other], canDiscover: true, onCreated: t.mock.fn() }
  const discover = t.mock.method(backupApi, "createBackupDiscovery", async () => job)
  await render(BackupDiscoveryPanel, props)
  await input(document.querySelector('input[id$="-folder"]'), "original")
  await render(BackupDiscoveryPanel, { ...props, destinations: [other] })
  assert.equal(document.querySelector('input[id$="-folder"]'), null)
  assert.ok(button("开始发现").disabled)
  await act(async () => document.querySelector("form").requestSubmit())
  assert.equal(discover.mock.callCount(), 0)
  await render(BackupDiscoveryPanel, { ...props, revision: "changed" })
  assert.equal(document.querySelector('input[id$="-folder"]').value, "")
  await click(button("开始发现"))
  assert.equal(discover.mock.callCount(), 1)
  assert.equal(discover.mock.calls[0].arguments[0].sourceFolderId, undefined)
})

test("an unsuccessful capabilities refresh locks both immediate and dialog snapshot submission", async (t) => {
  const { client, render } = renderPanel(t)
  const create = t.mock.method(backupApi, "createBackupSnapshot", async () => job)
  t.mock.method(backupApi, "backupUploadJobs", async () => ({ items: [], nextCursor: "" }))
  await render(BackupUploadPanel, uploadProps)
  await click(button("新建备份"))
  assert.equal(button("创建备份任务").disabled, false)
  backupApi.backupCapabilities.mock.mockImplementation(async () => {
    throw new Error("unavailable")
  })
  await act(async () => {
    await client.refetchQueries({ queryKey: ["admin", "backup-capabilities"] })
    await delay(20)
  })
  assert.ok(button("创建备份任务").disabled)
  await act(async () => document.querySelector("[role=dialog] form").requestSubmit())
  await render(BackupRunNowButton, { destination, editable: true, onCreated: t.mock.fn() })
  assert.ok(button("立即执行").disabled)
  await click(button("立即执行"))
  assert.equal(create.mock.callCount(), 0)
})

test("an open backup dialog cannot use hidden destinations or a replaced encryption recipient", async (t) => {
  const { client, render } = renderPanel(t)
  const create = t.mock.method(backupApi, "createBackupSnapshot", async () => job)
  t.mock.method(backupApi, "backupUploadJobs", async () => ({ items: [], nextCursor: "" }))
  await render(BackupUploadPanel, uploadProps)
  await click(button("新建备份"))
  await render(BackupUploadPanel, { ...uploadProps, destinations: [] })
  assert.ok(button("创建备份任务").disabled)
  await render(BackupUploadPanel, uploadProps)
  await act(async () => {
    client.setQueryData(["admin", "backup-capabilities", "user"], {
      onlineBackupAvailable: true,
      recipient: "password:changed",
    })
    await delay(20)
  })
  assert.ok(button("创建备份任务").disabled)
  assert.match(document.querySelector("[role=dialog] [role=alert]").textContent, /备份配置已变化/)
  await act(async () => document.querySelector("[role=dialog] form").requestSubmit())
  assert.equal(create.mock.callCount(), 0)
})

test("malformed capability flags cannot enable backup operations", async (t) => {
  const caps = {
    onlineBackupAvailable: true,
    restoreAvailable: true,
    discoveryAvailable: true,
    driveOAuthAvailable: false,
    recipient,
    restoreMaxBytes: 100,
  }
  let reply = caps
  t.mock.method(globalThis, "fetch", async () => Response.json(reply))
  assert.deepEqual(await backupApi.backupCapabilities(), caps)
  for (const patch of [
    { onlineBackupAvailable: "false" },
    { restoreMaxBytes: 0 },
    { recipient: {} },
    { recipient: "" },
    { discoveryAvailable: 1 },
  ]) {
    reply = { ...caps, ...patch }
    await assert.rejects(backupApi.backupCapabilities(), invalid)
  }
})

const detailKey = ["admin", "backup-job", "user", job.id]
const inspect = async () => {
  await click(document.querySelector('button[aria-label^="查看上传任务"]'))
  await act(async () => delay(20))
}
test("a pre-resume detail read cannot replace the accepted attempt and stop polling", async (t) => {
  const { client, render } = renderPanel(t)
  const failed = { ...job, status: "failed", canResume: true, resumeCount: 0 }
  const queued = { ...job, resumeCount: 1 }
  const late = Promise.withResolvers()
  t.mock.method(backupApi, "backupUploadJobs", async () => ({ items: [failed], nextCursor: "" }))
  const read = t.mock.method(backupApi, "backupUploadJob", async () => failed)
  const resume = t.mock.method(backupApi, "resumeBackupUpload", async () => queued)
  await render(BackupUploadPanel, uploadProps)
  await inspect()
  read.mock.mockImplementation(() => late.promise)
  await act(async () => {
    void client.refetchQueries({ queryKey: detailKey })
    await delay(10)
  })
  await click(button("继续上传"))
  assert.equal(resume.mock.callCount(), 1)
  await act(async () => {
    late.resolve(failed)
    await delay(20)
  })
  assert.equal(client.getQueryData(detailKey).status, "queued")
  assert.ok(button("取消备份"))
})

test("lost cancellation receipts reconcile the history and the active detail", async (t) => {
  const { client, render } = renderPanel(t)
  let current = job
  t.mock.method(backupApi, "backupUploadJobs", async () => ({ items: [current], nextCursor: "" }))
  t.mock.method(backupApi, "backupUploadJob", async () => current)
  t.mock.method(backupApi, "cancelBackupUpload", async () => {
    current = { ...job, status: "cancelled" }
    throw new Error("timeout")
  })
  await render(BackupUploadPanel, uploadProps)
  await inspect()
  await click(button("取消备份"))
  await act(async () => delay(15))
  assert.equal(client.getQueryData(detailKey).status, "cancelled")
  assert.equal(client.getQueryData(listKey).items[0].status, "cancelled")
  assert.equal(button("取消备份"), undefined)
})

test("closing backup dialogs aborts abandoned reads and reopening starts a fresh archive scan", async (t) => {
  const { client, render } = renderPanel(t)
  const directory = Promise.withResolvers()
  const detail = Promise.withResolvers()
  const scans = []
  let detailSignal
  t.mock.method(globalThis, "fetch", async (path, { signal }) => {
    if (path === "/api/admin/backups/jobs")
      return Response.json({ items: [finished], nextCursor: "" })
    if (path === "/api/admin/backups/artifacts") {
      scans.push(signal)
      if (scans.length === 1) return directory.promise
      return Response.json({ available: true, items: [], maxBytes: 1000 })
    }
    assert.equal(path, "/api/admin/backups/jobs/" + job.id)
    detailSignal = signal
    return detail.promise
  })
  await render(BackupUploadPanel, uploadProps)
  await click(button("上传归档"))
  await click(button("取消"))
  assert.equal(scans[0].aborted, true)
  await click(button("上传归档"))
  await act(async () => {
    directory.resolve(Response.json({ available: false, items: [], maxBytes: 1000 }))
    await delay(15)
  })
  assert.equal(scans.length, 2)
  assert.ok(document.body.textContent.includes("暂无已发布的加密归档"))
  await click(button("取消"))
  await inspect()
  await click(button("关闭"))
  assert.equal(detailSignal.aborted, true)
  await act(async () => detail.resolve(Response.json(finished)))
  assert.equal(client.getQueryData(detailKey), undefined)
})

test("admitting a backup from an older history page refreshes only the first page", async (t) => {
  const { client, render } = renderPanel(t)
  const cursors = []
  t.mock.method(backupApi, "backupUploadJobs", async (cursor) => {
    cursors.push(cursor)
    return { items: [], nextCursor: cursor ? "" : "older" }
  })
  t.mock.method(backupApi, "createBackupSnapshot", async () => job)
  await render(BackupUploadPanel, uploadProps)
  await click(button("下一页"))
  await act(async () => delay(15))
  await click(button("新建备份"))
  await click(button("创建备份任务"))
  await act(async () => delay(20))
  assert.deepEqual(cursors, ["", "older", ""])
  assert.ok(client.getQueryState(["admin", "backup-jobs", "user", "older"]).isInvalidated)
  assert.equal(client.getQueryData(detailKey).id, job.id)
})

test("leaving history cancels its pending page", async (t) => {
  const { render } = renderPanel(t)
  const response = Promise.withResolvers()
  const fetchPage = t.mock.method(globalThis, "fetch", () => response.promise)
  await render(BackupUploadPanel, uploadProps)
  await render(BackupRunNowButton, { destination, editable: true, onCreated: t.mock.fn() })
  assert.equal(fetchPage.mock.calls[0].arguments[1].signal.aborted, true)
  await act(async () => response.resolve(Response.json({ items: [], nextCursor: "" })))
})

const { BackupSchedulePanel } = await import("@/components/backup-schedule-panel")
const otherDestination = { ...destination, id: "secondary", name: "Secondary" }
const scheduleItem = {
  destinationId: otherDestination.id,
  enabled: false,
  time: "03:00",
  timezone: "UTC",
}

function scheduleHarness(t) {
  t.mock.timers.enable({ apis: ["Date", "setInterval", "setTimeout"], now: new Date("2026-01-01") })
  const { client, render } = renderPanel(t, 10000)
  let reply = { revision: "initial", items: [scheduleItem] }
  const reads = t.mock.method(globalThis, "fetch", async (path) => {
    assert.equal(path, "/api/admin/backups/schedules")
    return reply
      ? Response.json(reply)
      : Response.json({ error: "Schedule unavailable" }, { status: 503 })
  })
  return {
    client,
    reads,
    setReply: (value) => {
      reply = value
    },
    open: (selected) =>
      render(BackupSchedulePanel, {
        key: selected.id,
        destination: selected,
        destinationsRevision: "destinations",
        editable: true,
      }),
    advance: async (ms) => {
      await act(async () => t.mock.timers.tick(ms))
      await act(async () => t.mock.timers.tick(0))
    },
  }
}

test("backup schedules slow down when idle and refresh all destinations when a plan is active", async (t) => {
  const { client, reads, open, advance, setReply } = scheduleHarness(t)
  const key = ["admin", "backup-schedules", "user"]
  await open(destination)
  assert.equal(reads.mock.callCount(), 1)
  await advance(15000)
  await open(otherDestination)
  const readsAfterSwitch = reads.mock.callCount()
  for (let i = 0; i < 8; i++) await advance(30000)
  const readsAfterIdle = reads.mock.callCount()
  t.diagnostic(
    "requests after mount, switch and four minutes idle = 1, " +
      readsAfterSwitch +
      ", " +
      readsAfterIdle
  )
  assert.equal(readsAfterSwitch, 1)
  assert.equal(readsAfterIdle, 1)

  const active = { ...scheduleItem, enabled: true }
  setReply({ revision: "enabled", items: [active] })
  await advance(60000)
  assert.equal(reads.mock.callCount(), 2)
  assert.ok(document.body.textContent.includes("计划已启用"))
  await open(destination)
  assert.equal(reads.mock.callCount(), 2)
  const lastJobId = "a-recent-job"
  setReply({ revision: "enabled", items: [{ ...active, lastJobId }] })
  await advance(30000)
  assert.equal(reads.mock.callCount(), 3)
  assert.equal(client.getQueryData(key).items[0].lastJobId, lastJobId)

  setReply(undefined)
  await advance(30000)
  assert.equal(reads.mock.callCount(), 4)
  assert.ok(document.querySelector("[role=alert]"))
  assert.ok(button("设置计划").disabled)
  setReply({ revision: "disabled", items: [scheduleItem] })
  await advance(30000)
  assert.equal(reads.mock.callCount(), 5)
  assert.equal(document.querySelector("[role=alert]"), null)

  const capabilityReads = backupApi.backupCapabilities.mock.callCount()
  await click(document.querySelector('button[aria-label="刷新备份计划"]'))
  await advance(0)
  assert.equal(reads.mock.callCount(), 6)
  assert.equal(backupApi.backupCapabilities.mock.callCount(), capabilityReads + 1)
})

test("saving a backup schedule refreshes the idle catalog immediately", async (t) => {
  const originalFormData = globalThis.FormData
  globalThis.FormData = window.FormData
  t.after(() => {
    globalThis.FormData = originalFormData
  })
  const { reads, open, advance, setReply } = scheduleHarness(t)
  const write = t.mock.method(backupApi, "updateBackupSchedule", async (id, payload) => {
    assert.equal(id, otherDestination.id)
    assert.equal(payload.revision, "initial")
    assert.equal(payload.destinationsRevision, "destinations")
    assert.equal(payload.expectedRecipient, recipient)
    assert.equal(payload.enabled, true)
    setReply({ revision: "saved", items: [{ ...scheduleItem, enabled: true }] })
    return { ok: true }
  })
  await open(otherDestination)
  await advance(0)
  assert.equal(reads.mock.callCount(), 1)
  assert.equal(button("设置计划").disabled, false)
  await click(button("设置计划"))
  await click(document.querySelector('[role="switch"]'))
  await act(async () => document.querySelector('[role="dialog"] form').requestSubmit())
  await advance(0)
  assert.equal(write.mock.callCount(), 1)
  assert.equal(reads.mock.callCount(), 2)
  assert.ok(document.body.textContent.includes("计划已启用"))
})

const discovered = {
  id: "bdi_" + "a".repeat(64),
  originalDestinationId: destination.id,
  objectKey: "first-archive",
  sha256: "b".repeat(64),
  bytes: 120,
  completedAt: job.createdAt,
}
const discoveryProps = {
  source: { ...finished, kind: "discover", discovery: { ready: true, count: 2 } },
  destinations: [destination],
  restoreAvailable: true,
  restoreMaxBytes: 200,
}

test("discovery pages reject ambiguous restore targets and broken cursors", async (t) => {
  let reply
  t.mock.method(globalThis, "fetch", async () => Response.json(reply))
  const read = () => backupApi.backupDiscoveryEntries(job.id, "current")
  const valid = { items: [discovered], nextCursor: "" }
  for (reply of [
    null,
    {},
    { items: [null], nextCursor: "" },
    { ...valid, nextCursor: "current" },
    { ...valid, nextCursor: 1 },
    { items: [], nextCursor: "another" },
    { items: [discovered, discovered], nextCursor: "" },
    ...[
      { sha256: undefined },
      { sha256: "ab" },
      { bytes: null },
      { bytes: 0 },
      { bytes: 1.5 },
      { id: "" },
      { objectKey: {} },
      { completedAt: "bad" },
      { originalDestinationId: " " },
    ].map((change) => ({ ...valid, items: [{ ...discovered, ...change }] })),
  ])
    await assert.rejects(read, invalid)
  reply = valid
  assert.deepEqual(await read(), valid)
})

test("paging cloud indexes withdraws the old restore action until the new page arrives", async (t) => {
  const { render } = renderPanel(t)
  const next = Promise.withResolvers()
  t.mock.method(globalThis, "fetch", async (url) =>
    url.endsWith("?cursor=another")
      ? next.promise
      : Response.json({ items: [discovered], nextCursor: "another" })
  )
  await render(BackupDiscoveryResults, discoveryProps)
  assert.equal(button("恢复此备份").disabled, false)
  await click(button("下一页"))
  assert.equal(!!button("恢复此备份"), false)
  await act(async () => {
    next.resolve(
      Response.json({
        items: [
          { ...discovered, id: "bdi_" + "c".repeat(64), objectKey: "second-archive", bytes: 300 },
        ],
        nextCursor: "",
      })
    )
    await delay(25)
  })
  assert.match(document.body.textContent, /second-archive/)
  assert.equal(button("恢复此备份").disabled, true)
  await click(button("上一页"))
  assert.equal(button("恢复此备份").disabled, false)
})

test("a rejected discovery refresh cannot leave cached restore actions active", async (t) => {
  const { client, render } = renderPanel(t)
  let item = discovered
  t.mock.method(globalThis, "fetch", async () => Response.json({ items: [item], nextCursor: "" }))
  await render(BackupDiscoveryResults, discoveryProps)
  assert.equal(button("恢复此备份").disabled, false)
  item = { ...item, sha256: "" }
  await act(async () => {
    await client.invalidateQueries({ queryKey: ["admin", "backup-discovery-entries"] })
    await delay(20)
  })
  assert.ok(document.querySelector("[role=alert]"))
  assert.equal(!!button("恢复此备份"), false)
  item = discovered
  await click(button("重试"))
  await act(async () => delay(20))
  assert.equal(button("恢复此备份").disabled, false)
})

test("restore confirmation needs the selected index's own size and digest", async (t) => {
  const { render } = renderPanel(t)
  const show = (change) =>
    render(BackupRestoreDialog, {
      ...discoveryProps,
      available: true,
      maxBytes: 200,
      discoveryEntry: { ...discovered, ...change },
    })
  await show({})
  await click(button("恢复此备份"))
  assert.ok(document.querySelector("[role=dialog]").textContent.includes(discovered.sha256))
  await show({ sha256: "" })
  assert.equal(document.querySelector("[role=dialog]"), null)
  assert.equal(button("恢复此备份").disabled, true)
  await show({ bytes: undefined })
  assert.equal(button("恢复此备份").disabled, true)
  await show({})
  assert.equal(button("恢复此备份").disabled, false)
  assert.equal(document.querySelector("[role=dialog]"), null)
})
