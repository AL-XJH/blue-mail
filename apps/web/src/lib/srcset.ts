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

const SPACE = /[\t\n\f\r ]/
const DESCRIPTOR = /^(?:0*[1-9]\d*w|(?:\d+(?:\.\d+)?|\.\d+)(?:[eE][+-]?\d+)?x)$/

function collectCandidates(value: string, isRemote?: (url: string) => boolean) {
  // 内嵌图片可能有数百 KB。一次搜索 URL 结尾，避免对每个 Base64 字符调用
  // 正则。游标仅属于本轮解析，isRemote 回调可安全地再次调用解析器。
  const urlEnd = new RegExp(SPACE, "g")
  const out: SrcsetCandidate[] = []
  let removed = false
  let i = 0
  while (i < value.length) {
    while (i < value.length && (SPACE.test(value[i]) || value[i] === ",")) i++
    if (i >= value.length) break
    const start = i
    urlEnd.lastIndex = start
    i = urlEnd.exec(value)?.index ?? value.length
    let end = i
    while (end > start && value[end - 1] === ",") end--
    const url = value.slice(start, end)
    // 即便描述符不在支持的子集内，也要检查原 URL，避免把远程候选原样保留。
    const remote = isRemote?.(url) ?? false
    if (remote) removed = true
    let descriptor = ""
    if (end === i) {
      while (i < value.length && SPACE.test(value[i])) i++
      const descriptorStart = i
      let inParens = false
      while (i < value.length) {
        if (value[i] === "," && !inParens) break
        if (value[i] === "(") inParens = true
        if (value[i] === ")") inParens = false
        i++
      }
      end = i
      while (end > descriptorStart && SPACE.test(value[end - 1])) end--
      descriptor = value.slice(descriptorStart, end)
      // 丢弃整个无效候选，不能在重建时将它变成可加载的默认图。
      if (descriptor && !DESCRIPTOR.test(descriptor)) continue
    }
    if (url && !remote) out.push({ url, descriptor })
  }
  return { candidates: out, removed }
}

export function parseSrcset(value: string): SrcsetCandidate[] {
  return collectCandidates(value).candidates
}

// 返回 null 表示没有远程候选（srcset 原样保留）；否则返回只含安全候选的
// srcset，可能是空串（整条都要删除）。
export function rebuildSrcsetWithoutRemote(
  value: string,
  isRemote: (url: string) => boolean
): string | null {
  const { candidates, removed } = collectCandidates(value, isRemote)
  if (!removed) return null
  return candidates
    .map((candidate) =>
      candidate.descriptor ? `${candidate.url} ${candidate.descriptor}` : candidate.url
    )
    .join(", ")
}
