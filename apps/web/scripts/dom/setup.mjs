import { createRequire, registerHooks } from "node:module"
import { existsSync, readFileSync } from "node:fs"
import { fileURLToPath } from "node:url"
import ts from "typescript"

// Resolve the optional DOM runtime from NODE_PATH without changing the app's dependency graph.
const { JSDOM } = createRequire(import.meta.url)("jsdom")
const dom = new JSDOM('<div id="root"></div>', {
  url: "http://localhost/",
  pretendToBeVisual: true,
})
for (const name of [
  "window",
  "document",
  "Element",
  "DOMRect",
  "Document",
  "DocumentFragment",
  "ShadowRoot",
  "HTMLElement",
  "HTMLInputElement",
  "Node",
  "NodeFilter",
  "EventTarget",
  "Event",
  "CustomEvent",
  "MutationObserver",
  "getComputedStyle",
  "requestAnimationFrame",
  "cancelAnimationFrame",
]) {
  globalThis[name] = dom.window[name]
}
window.ResizeObserver = globalThis.ResizeObserver = class {
  observe() {}
  unobserve() {}
  disconnect() {}
}
globalThis.IS_REACT_ACT_ENVIRONMENT = true

const src = new URL("../../src/", import.meta.url)
registerHooks({
  resolve(specifier, context, next) {
    if (
      specifier.startsWith("@/") ||
      (context.parentURL?.startsWith(src.href) && specifier.startsWith("."))
    ) {
      const base = specifier.startsWith("@/")
        ? new URL(specifier.slice(2), src)
        : new URL(specifier, context.parentURL)
      for (const ext of [".tsx", ".ts"]) {
        const url = base.href + ext
        if (existsSync(new URL(url))) return { url, shortCircuit: true }
      }
    }
    return next(specifier, context)
  },
  load(url, context, next) {
    if (!url.startsWith(src.href)) return next(url, context)
    const fileName = fileURLToPath(url)
    const { outputText } = ts.transpileModule(readFileSync(fileName, "utf8"), {
      fileName,
      compilerOptions: {
        jsx: ts.JsxEmit.ReactJSX,
        module: ts.ModuleKind.ESNext,
        target: ts.ScriptTarget.ES2022,
      },
    })
    return { source: outputText, format: "module", shortCircuit: true }
  },
})

const { act } = await import("react")
export const click = (element) => act(async () => element.click())
export const button = (text) =>
  [...document.querySelectorAll("button")].find((node) => node.textContent === text)
export const input = (element, value) =>
  act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(element, value)
    element.dispatchEvent(new Event("input", { bubbles: true }))
  })
