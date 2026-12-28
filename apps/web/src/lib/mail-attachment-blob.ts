import { authSessionGeneration } from "./auth-session"

const previewImageTypes = new Map([
  ["png", "image/png"],
  ["jpg", "image/jpeg"],
  ["jpeg", "image/jpeg"],
  ["gif", "image/gif"],
  ["webp", "image/webp"],
  ["bmp", "image/bmp"],
  ["avif", "image/avif"],
])
const previewImageMimes = new Set(previewImageTypes.values())

export function isPdfAttachment(filename: string, contentType: string): boolean {
  const mime = contentType.split(";")[0].trim().toLowerCase()
  if (mime && mime !== "application/octet-stream") return mime === "application/pdf"
  return /\.pdf$/i.test(filename)
}

// 部分客户端把图片作为通用二进制附件发送。只对缺失或通用类型回退，
// 明确声明的 HTML、SVG 等类型不能靠改文件名获得预览入口。
export function previewImageMime(filename: string, contentType: string): string {
  const mime = contentType.split(";")[0].trim().toLowerCase()
  if (mime && mime !== "application/octet-stream") return previewImageMimes.has(mime) ? mime : ""
  const extension = /\.([a-z]+)$/i.exec(filename)?.[1]
  return extension ? (previewImageTypes.get(extension.toLowerCase()) ?? "") : ""
}

// 预览、转发、草稿都需要完整的下载响应。拒绝登录页、分段内容和空响应。
export async function fetchMailAttachment(
  href: string,
  signal?: AbortSignal,
  request: typeof fetch = fetch
) {
  signal?.throwIfAborted()
  const pending = request(href, { credentials: "same-origin", redirect: "error", signal })
  const response = await new Promise<Response>((resolve, reject) => {
    // 收到响应头前还没有可取消的 reader。即使传输层忽略中断，也要释放
    // 等待中的草稿和预览，迟到的响应只关闭流，不再读取。
    const abort = () => reject(signal?.reason)
    if (signal?.aborted) abort()
    else signal?.addEventListener("abort", abort, { once: true })
    pending.then(
      (result) => {
        signal?.removeEventListener("abort", abort)
        if (signal?.aborted) void result.body?.cancel().catch(() => undefined)
        else resolve(result)
      },
      (error) => {
        signal?.removeEventListener("abort", abort)
        reject(error)
      }
    )
  })
  if (
    response.status !== 200 ||
    response.headers.has("Content-Range") ||
    !/^attachment(?:\s*;|$)/i.test(response.headers.get("Content-Disposition") || "")
  ) {
    // cancel() 可能等待底层连接甚至同一响应的另一条分支，不能阻塞其余附件。
    void response.body?.cancel().catch(() => undefined)
    throw new Error("attachment download failed (" + response.status + ")")
  }
  return response
}

// 只存带 {0} 的源文案，渲染时再插值，保证翻译词条能命中。
const PREVIEW_TOO_LARGE_ERROR = "附件超过 {0} MB，请下载后查看。"

export class AttachmentPreviewError extends Error {}

// 本地存储记录原始字节数。直连 IMAP 仅在 HTTP 未压缩时可以用响应长度核对。
export async function readPreviewBlob(
  response: Response,
  maxBytes: number,
  storedSize?: number,
  onProgress?: () => void,
  signal?: AbortSignal
) {
  const length = response.headers.get("Content-Length")
  const declared =
    length !== null && !response.headers.has("Content-Encoding") ? Number(length) : undefined
  const expected = storedSize ?? declared
  const incomplete = "附件大小与记录不符，请重新加载邮件。"
  if (declared !== undefined && (declared > maxBytes || declared !== expected)) {
    void response.body?.cancel().catch(() => undefined)
    throw new AttachmentPreviewError(declared > maxBytes ? PREVIEW_TOO_LARGE_ERROR : incomplete)
  }
  const reader = response.body?.getReader()
  const chunks: BlobPart[] = []
  let total = 0
  if (reader) {
    // 收到响应头后直接取消正在等待的 read，即使传输层不再响应 fetch 的信号。
    const cancel = () => void reader.cancel().catch(() => undefined)
    signal?.addEventListener("abort", cancel, { once: true })
    try {
      signal?.throwIfAborted()
      for (;;) {
        const { done, value } = await reader.read()
        signal?.throwIfAborted()
        if (done) break
        total += value.byteLength
        if (total > maxBytes || (expected !== undefined && total > expected)) {
          throw new AttachmentPreviewError(total > maxBytes ? PREVIEW_TOO_LARGE_ERROR : incomplete)
        }
        if (value.byteLength) onProgress?.()
        chunks.push(value)
      }
    } catch (error) {
      cancel()
      throw error
    } finally {
      signal?.removeEventListener("abort", cancel)
      reader.releaseLock()
    }
  }
  if (expected !== undefined && total !== expected) throw new AttachmentPreviewError(incomplete)
  return new Blob(chunks)
}

// 附件使用原生 fetch，绕过了 JSON 请求层的会话检查。换号后整次加载作废。
export function checkAttachmentSession(generation: number) {
  if (authSessionGeneration() !== generation) throw new DOMException("会话已变化", "AbortError")
}

// fetch 在收到响应头时就会完成。读流也要有超时，单件卡住不能阻塞整个草稿。
// 只限制无进展时间，慢速下载仍可继续；用户切换邮件时沿用外层取消信号。
export async function loadAttachmentBlob(
  href: string,
  maxBytes: number,
  storedSize?: number,
  signal?: AbortSignal,
  request: typeof fetch = fetch
) {
  signal?.throwIfAborted()
  const generation = authSessionGeneration()
  const controller = new AbortController()
  const abort = () => controller.abort(signal?.reason)
  signal?.addEventListener("abort", abort, { once: true })
  const idleMs = 60_000
  let deadline = performance.now() + idleMs
  let timer: ReturnType<typeof setTimeout>
  let timedOut = false
  // 高频小分块只延后截止时间，原定时器醒来后再补等剩余时间。
  function progress() {
    checkAttachmentSession(generation)
    deadline = performance.now() + idleMs
  }
  function checkIdle() {
    const remaining = deadline - performance.now()
    if (remaining > 0) {
      timer = setTimeout(checkIdle, Math.ceil(remaining))
      return
    }
    timedOut = true
    controller.abort()
  }
  timer = setTimeout(checkIdle, idleMs)
  try {
    const response = await fetchMailAttachment(href, controller.signal, request)
    if (controller.signal.aborted || generation !== authSessionGeneration()) {
      void response.body?.cancel().catch(() => undefined)
      controller.signal.throwIfAborted()
      checkAttachmentSession(generation)
    }
    progress()
    const blob = await readPreviewBlob(response, maxBytes, storedSize, progress, controller.signal)
    controller.signal.throwIfAborted()
    checkAttachmentSession(generation)
    return { blob, contentType: response.headers.get("Content-Type") }
  } catch (error) {
    if (timedOut) throw new AttachmentPreviewError("附件加载超时，请稍后重试。")
    throw error
  } finally {
    clearTimeout(timer)
    signal?.removeEventListener("abort", abort)
  }
}
