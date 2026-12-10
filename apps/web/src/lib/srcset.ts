// srcset 是「逗号分隔的候选 + 空白分隔的 descriptor」，但 data: URI 自身带逗号。
// 按逗号整体 split 会把 data URI 拆碎、把纯 data: 的候选误判成远程地址并整条
// 删除（srcset-only 的图片于是变成破图）。
//
// 分词规则（对齐 HTML 规范的实用子集）：
// - 候选 URL 读到空白为止；URL 末尾的逗号属于分隔符，要剥掉；
// - 只有单个合法的 `2x` / `.5x` / `100w` descriptor 才算数；否则空白后的
//   尾串是无效内容，跳过而不是当作新候选。这样 `a.png auto` 不会产出
//   `auto` 候选，`url, url2`（逗号后带空格）也不会被整体读成 descriptor。
type SrcsetCandidate = { url: string; descriptor: string }

const DESCRIPTOR = /^(?:\d+w|(?:\d+(?:\.\d+)?|\.\d+)(?:[eE][+-]?\d+)?x)$/

export function parseSrcset(value: string): SrcsetCandidate[] {
  const out: SrcsetCandidate[] = []
  let i = 0
  while (i < value.length) {
    while (i < value.length && /[\s,]/.test(value[i])) i++
    if (i >= value.length) break
    const start = i
    while (i < value.length && !/\s/.test(value[i])) i++
    const rawUrl = value.slice(start, i)
    const endedWithComma = /,$/.test(rawUrl)
    const url = rawUrl.replace(/,+$/, "").trim()
    let descriptor = ""
    if (!endedWithComma) {
      let end = i
      while (end < value.length && value[end] !== ",") end++
      const candidate = value.slice(i, end).trim()
      if (candidate !== "" && DESCRIPTOR.test(candidate)) {
        descriptor = candidate
      }
      i = end
    }
    if (url) out.push({ url, descriptor })
    if (i < value.length && value[i] === ",") i++
  }
  return out
}

// 返回 null 表示没有远程候选（srcset 原样保留）；否则返回只含安全候选的
// srcset，可能是空串（整条都要删除）。
export function rebuildSrcsetWithoutRemote(
  value: string,
  isRemote: (url: string) => boolean
): string | null {
  const candidates = parseSrcset(value)
  if (!candidates.some((candidate) => isRemote(candidate.url))) return null
  return candidates
    .filter((candidate) => !isRemote(candidate.url))
    .map((candidate) =>
      candidate.descriptor ? `${candidate.url} ${candidate.descriptor}` : candidate.url
    )
    .join(", ")
}
