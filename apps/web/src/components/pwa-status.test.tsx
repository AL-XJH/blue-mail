// node --import ./scripts/dom/setup.mjs --test src/components/pwa-*.test.tsx
import assert from "node:assert/strict"
import { test, type TestContext } from "node:test"
import { act, StrictMode } from "react"
import { createRoot } from "react-dom/client"
import { PwaStatus } from "./pwa-status"

type Registration = {
  active: object | null
  installing: (EventTarget & { state: string }) | null
}

function setup(t: TestContext, online = true) {
  const root = createRoot(document.getElementById("root")!)
  const register = t.mock.fn(
    async (_path: string, _options: RegistrationOptions): Promise<Registration> => ({
      active: {},
      installing: null,
    })
  )
  Object.defineProperty(window, "isSecureContext", { configurable: true, value: true })
  Object.defineProperties(window.navigator, {
    serviceWorker: {
      configurable: true,
      value: { register, getRegistration: async () => undefined },
    },
    onLine: { configurable: true, get: () => online },
  })
  t.after(async () => {
    await act(async () => root.unmount())
    Reflect.deleteProperty(window, "isSecureContext")
    Reflect.deleteProperty(window.navigator, "onLine")
    Reflect.deleteProperty(window.navigator, "serviceWorker")
    Reflect.deleteProperty(document, "hidden")
    window.localStorage.clear()
  })
  return {
    register,
    render: (production = true) =>
      act(async () => {
        root.render(
          <StrictMode>
            <PwaStatus production={production} />
          </StrictMode>
        )
      }),
    connect: (value: boolean, event = value ? "online" : "offline") =>
      act(async () => {
        online = value
        window.dispatchEvent(new Event(event))
      }),
    visibility: (hidden: boolean, connected: boolean) =>
      act(async () => {
        online = connected
        Object.defineProperty(document, "hidden", { configurable: true, value: hidden })
        document.dispatchEvent(new Event("visibilitychange"))
      }),
    status: () => document.querySelector('[role="status"]')?.textContent,
  }
}

test("StrictMode mounts one manifest, one worker and updates live network status", async (t) => {
  const app = setup(t)
  await app.render()
  assert.equal(
    document.head.querySelectorAll('link[rel="manifest"][href="/manifest.webmanifest"]').length,
    1
  )
  assert.equal(
    document.head.querySelector('link[rel="apple-touch-icon"]')?.getAttribute("href"),
    "/apple-touch-icon.png"
  )
  assert.equal(app.status(), "")
  await app.connect(false)
  assert.match(app.status()!, /已离线/)
  await app.connect(true)
  assert.equal(app.status(), "网络已恢复")
  await app.connect(false, "pageshow")
  assert.match(app.status()!, /已离线/)
  assert.equal(app.register.mock.callCount(), 1)
  assert.deepEqual(app.register.mock.calls[0].arguments, [
    new URL("/service-worker.js", window.location.origin).href,
    { scope: "/", updateViaCache: "none" },
  ])
})

test("offline startup defers registration and a rejected registration can recover", async (t) => {
  const app = setup(t, false)
  app.register.mock.mockImplementationOnce(async () => {
    throw new Error("storage disabled")
  })
  await app.render()
  assert.equal(app.register.mock.callCount(), 0)
  assert.match(app.status()!, /已离线/)
  await app.connect(true)
  await app.connect(false)
  await app.connect(true)
  assert.equal(app.register.mock.callCount(), 2)
  assert.equal(app.status(), "网络已恢复")
})

test("pageshow recovers a missed online event and a failed precache permits retry", async (t) => {
  const app = setup(t, false)
  const installing = Object.assign(new EventTarget(), { state: "installing" })
  app.register.mock.mockImplementationOnce(async () => ({ active: null, installing }))
  await app.render()
  await app.connect(true, "pageshow")
  assert.equal(app.register.mock.callCount(), 1)
  installing.state = "redundant"
  installing.dispatchEvent(new Event("statechange"))
  await app.connect(true)
  assert.equal(app.register.mock.callCount(), 2)
  await app.connect(true, "pageshow")
  assert.equal(app.register.mock.callCount(), 2)
})

test("returning to the tab reconciles silent network changes and a remote dismissal", async (t) => {
  const app = setup(t, false)
  await app.render()
  await invite()
  await app.visibility(true, true)
  assert.equal(app.register.mock.callCount(), 0)
  await app.visibility(false, true)
  assert.equal(app.register.mock.callCount(), 1)
  assert.equal(app.status(), "网络已恢复")
  assert.ok(banner())
  await app.visibility(true, true)
  window.localStorage.setItem(reminder, String(Date.now() + 86400000))
  await app.visibility(false, true)
  assert.ok(!banner())
  await app.visibility(false, false)
  assert.match(app.status()!, /已离线/)
  assert.equal(app.register.mock.callCount(), 1)
})

test("pageshow reconciles a missed worker state change without waiting for another event", async (t) => {
  const app = setup(t)
  const installing = Object.assign(new EventTarget(), { state: "installing" })
  app.register.mock.mockImplementationOnce(async () => ({ active: null, installing }))
  await app.render()
  installing.state = "redundant"
  await app.connect(true, "pageshow")
  assert.equal(app.register.mock.callCount(), 2)
  installing.dispatchEvent(new Event("statechange"))
  await app.connect(true)
  assert.equal(app.register.mock.callCount(), 2)
})

test("reconnects during registration coalesce into one retry on failure", async (t) => {
  const app = setup(t)
  let reject!: (reason: Error) => void
  app.register.mock.mockImplementationOnce(() => new Promise((_, fail) => (reject = fail)))
  await app.render()
  await app.connect(false)
  await app.connect(true)
  await app.connect(true)
  assert.equal(app.register.mock.callCount(), 1)
  await act(async () => reject(new Error("disconnected")))
  assert.equal(app.register.mock.callCount(), 2)
})

test("a pending install discards queued retries on success or unmount", async (t) => {
  const app = setup(t)
  for (const state of ["installed", "redundant"]) {
    const installing = Object.assign(new EventTarget(), { state: "installing" })
    app.register.mock.mockImplementationOnce(async () => ({ active: null, installing }))
    await app.render()
    const calls = app.register.mock.callCount()
    await app.connect(true)
    if (state === "redundant") await app.render(false)
    installing.state = state
    installing.dispatchEvent(new Event("statechange"))
    await app.connect(true)
    assert.equal(app.register.mock.callCount(), calls)
    await app.render(false)
  }
})

test("development and insecure origins retain offline status without PWA side effects", async (t) => {
  const app = setup(t)
  await app.render(false)
  Object.defineProperty(window, "isSecureContext", { value: false })
  await app.render()
  await app.connect(false)
  assert.match(app.status()!, /已离线/)
  assert.equal(app.register.mock.callCount(), 0)
  assert.equal(document.head.querySelector('link[rel="manifest"]'), null)
})

const banner = () => document.querySelector('section[aria-label="安装 LapisMail"]')

async function invite(outcome = "accepted", prompt = async () => {}) {
  const event = Object.assign(new Event("beforeinstallprompt", { cancelable: true }), {
    prompt,
    userChoice: Promise.resolve({ outcome }),
  })
  await act(async () => {
    window.dispatchEvent(event)
  })
  return event
}

test("a deferred invitation survives loss of connectivity and prompts only on a single user click", async (t) => {
  const app = setup(t)
  await app.render()
  assert.equal(banner(), null)
  const prompt = t.mock.fn(async () => {})
  const event = await invite("accepted", prompt)
  assert.equal(event.defaultPrevented, true)
  assert.ok(banner())
  await app.connect(false)
  assert.equal(banner(), null)
  await app.connect(true)
  const install = banner()!.querySelector("button")!
  assert.equal(prompt.mock.callCount(), 0)
  await act(async () => {
    install.click()
    install.click()
  })
  assert.equal(prompt.mock.callCount(), 1)
  assert.equal(banner(), null)
  await invite()
  assert.equal(banner(), null)
})

test("install errors stay dismissible and a new invitation is cleared by appinstalled", async (t) => {
  const app = setup(t)
  await app.render()
  await invite("accepted", async () => {
    throw new Error("blocked")
  })
  await act(async () => banner()!.querySelector("button")!.click())
  assert.match(banner()!.textContent!, /浏览器菜单/)
  await invite()
  assert.ok(banner())
  await act(async () => {
    window.dispatchEvent(new Event("appinstalled"))
  })
  assert.equal(banner(), null)
})

for (const action of ["dismiss", "decline"]) {
  test(
    action + " suppresses repeat invitations across mounts until the reminder expires",
    async (t) => {
      const app = setup(t)
      await app.render()
      await invite("dismissed")
      const selector = action === "dismiss" ? 'button[aria-label="暂不提示安装"]' : "button"
      await act(async () => banner()!.querySelector<HTMLButtonElement>(selector)!.click())
      assert.equal(banner(), null)
      await app.render(false)
      await app.render()
      assert.equal((await invite()).defaultPrevented, true)
      assert.equal(banner(), null)
      await app.render(false)
      const now = Date.now()
      t.mock.method(Date, "now", () => now + 8 * 86400000)
      await app.render()
      await invite()
      assert.ok(banner())
    }
  )
}

const reminder = "blue-mail:pwa-remind-after"

test("an open tab restores its unused invitation at expiry without prompting automatically", async (t) => {
  t.mock.timers.enable({ apis: ["Date", "setTimeout"], now: Date.now() })
  const app = setup(t)
  await app.render()
  const prompt = t.mock.fn(async () => {})
  await invite("accepted", prompt)
  await act(async () =>
    banner()!.querySelector<HTMLButtonElement>('[aria-label="暂不提示安装"]')!.click()
  )
  await act(async () => t.mock.timers.tick(7 * 86400000 - 1))
  assert.ok(!banner())
  await act(async () => t.mock.timers.tick(1))
  assert.ok(banner())
  assert.equal(prompt.mock.callCount(), 0)
  await act(async () => banner()!.querySelector("button")!.click())
  assert.equal(prompt.mock.callCount(), 1)
})

test("a remote extension keeps the offer hidden until the newer deadline", async (t) => {
  const now = Date.now()
  const day = 86400000
  t.mock.timers.enable({ apis: ["Date", "setTimeout"], now })
  const app = setup(t)
  window.localStorage.setItem(reminder, String(now + day))
  await app.render()
  await invite()
  window.localStorage.setItem(reminder, String(now + 2 * day))
  await act(async () => t.mock.timers.tick(day))
  assert.ok(!banner())
  await act(async () => t.mock.timers.tick(day))
  assert.ok(banner())
})

test("a storage failure preserves the local pause until its deadline", async (t) => {
  t.mock.timers.enable({ apis: ["Date", "setTimeout"], now: Date.now() })
  const app = setup(t)
  t.mock.method(window.Storage.prototype, "setItem", () => {
    throw new Error("storage unavailable")
  })
  await app.render()
  await invite()
  await act(async () =>
    banner()!.querySelector<HTMLButtonElement>('[aria-label="暂不提示安装"]')!.click()
  )
  await act(async () => t.mock.timers.tick(7 * 86400000 - 1))
  await app.connect(true, "pageshow")
  assert.ok(!banner())
  await act(async () => t.mock.timers.tick(1))
  assert.ok(banner())
})

test("returning after a remote snooze offers only the latest invitation", async (t) => {
  const app = setup(t)
  const now = Date.now()
  window.localStorage.setItem(reminder, String(now + 86400000))
  await app.render()
  const first = t.mock.fn(async () => {})
  const latest = t.mock.fn(async () => {})
  await invite("accepted", first)
  await invite("accepted", latest)
  assert.ok(!banner())
  t.mock.method(Date, "now", () => now + 2 * 86400000)
  await app.visibility(false, true)
  assert.ok(banner())
  await act(async () => banner()!.querySelector("button")!.click())
  assert.equal(first.mock.callCount(), 0)
  assert.equal(latest.mock.callCount(), 1)
})

test("declining consumes the invitation and installation cancels a snoozed replacement", async (t) => {
  const app = setup(t)
  await app.render()
  await invite("dismissed")
  await act(async () => banner()!.querySelector("button")!.click())
  const expiry = Number(window.localStorage.getItem(reminder))
  t.mock.method(Date, "now", () => expiry)
  await app.connect(true, "pageshow")
  assert.ok(!banner())
  await invite()
  assert.ok(banner())
  await act(async () =>
    banner()!.querySelector<HTMLButtonElement>('[aria-label="暂不提示安装"]')!.click()
  )
  await act(async () => {
    window.dispatchEvent(new Event("appinstalled"))
  })
  window.localStorage.clear()
  await app.connect(true, "pageshow")
  await invite()
  assert.ok(!banner())
})

for (const type of ["storage", "pageshow"]) {
  test(type + " retires a visible offer dismissed in another tab", async (t) => {
    const app = setup(t)
    await app.render()
    await invite()
    assert.ok(banner())
    window.localStorage.setItem(reminder, String(Date.now() + 86400000))
    await act(async () => {
      window.dispatchEvent(
        type === "storage" ? new window.StorageEvent(type, { key: reminder }) : new Event(type)
      )
    })
    assert.ok(!banner())
    await invite()
    assert.ok(!banner())
  })
}

test("a click before the offline event does not consume a single-use offer", async (t) => {
  const app = setup(t)
  await app.render()
  const prompt = t.mock.fn(async () => {})
  await invite("accepted", prompt)
  await app.visibility(true, false)
  await act(async () => banner()!.querySelector("button")!.click())
  assert.equal(prompt.mock.callCount(), 0)
  await app.visibility(false, false)
  assert.equal(banner(), null)
  await app.connect(true)
  await act(async () => banner()!.querySelector("button")!.click())
  assert.equal(prompt.mock.callCount(), 1)
})

test("a stale click cannot prompt between a remote dismissal and the storage event", async (t) => {
  const app = setup(t)
  await app.render()
  const prompt = t.mock.fn(async () => {})
  await invite("accepted", prompt)
  window.localStorage.setItem(reminder, String(Date.now() + 86400000))
  await act(async () => banner()!.querySelector("button")!.click())
  assert.equal(prompt.mock.callCount(), 0)
  assert.ok(!banner())
})

function pendingDialog() {
  let resolve!: () => void
  let reject!: (error: Error) => void
  const promise = new Promise<void>((yes, no) => {
    resolve = yes
    reject = no
  })
  return { promise, resolve, reject }
}

test("appinstalled wins over a late dismissal from the pending browser dialog", async (t) => {
  const app = setup(t)
  await app.render()
  const dialog = pendingDialog()
  await invite("dismissed", () => dialog.promise)
  await act(async () => banner()!.querySelector("button")!.click())
  await act(async () => {
    window.dispatchEvent(new Event("appinstalled"))
    dialog.resolve()
  })
  assert.equal(window.localStorage.getItem(reminder), null)
  assert.ok(!banner())
})

test("a dialog from a previous mount cannot snooze a new installation offer", async (t) => {
  const app = setup(t)
  await app.render()
  const dialog = pendingDialog()
  await invite("dismissed", () => dialog.promise)
  await act(async () => banner()!.querySelector("button")!.click())
  await app.render(false)
  await app.render()
  const prompt = t.mock.fn(async () => {})
  await invite("accepted", prompt)
  await act(async () => dialog.resolve())
  assert.equal(window.localStorage.getItem(reminder), null)
  await act(async () => banner()!.querySelector("button")!.click())
  assert.equal(prompt.mock.callCount(), 1)
})

test("a rejected prompt preserves only the newest deferred invitation for a fresh click", async (t) => {
  const app = setup(t)
  await app.render()
  const dialog = pendingDialog()
  await invite("accepted", () => dialog.promise)
  await act(async () => banner()!.querySelector("button")!.click())
  const first = t.mock.fn(async () => {})
  const latest = t.mock.fn(async () => {})
  await invite("accepted", first)
  await invite("accepted", latest)
  assert.equal(banner(), null)
  await act(async () => dialog.reject(new Error("prompt failed")))
  assert.equal(latest.mock.callCount(), 0)
  assert.equal(banner()?.querySelector("button")?.textContent, "安装")
  await act(async () => banner()!.querySelector("button")!.click())
  assert.equal(first.mock.callCount(), 0)
  assert.equal(latest.mock.callCount(), 1)
})

test("iOS offers manual instructions only outside standalone mode", async (t) => {
  const app = setup(t)
  Object.defineProperties(window.navigator, {
    userAgent: { configurable: true, value: "Mobile Safari" },
    standalone: { configurable: true, value: false },
  })
  t.after(() => {
    Reflect.deleteProperty(window.navigator, "userAgent")
    Reflect.deleteProperty(window.navigator, "standalone")
  })
  await app.render()
  assert.match(banner()!.textContent!, /分享.*添加到主屏幕/)
  await app.render(false)
  Object.defineProperty(window.navigator, "standalone", { value: true })
  await app.render()
  await invite()
  assert.ok(!banner())
})
