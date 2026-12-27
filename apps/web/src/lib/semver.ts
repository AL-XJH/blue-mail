type ParsedVersion = {
  major: string
  minor: string
  patch: string
  prerelease: string[]
}

function parseVersion(raw: unknown): ParsedVersion | null {
  if (typeof raw !== "string") return null
  const match =
    /^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$/.exec(
      raw
    )
  if (!match) return null
  const prerelease = match[4]
    ? match[4].split(".").map((part) => {
        if (!part || (/^\d+$/.test(part) && part.length > 1 && part.startsWith("0"))) {
          return null
        }
        return part
      })
    : []
  if (prerelease.some((part) => part === null)) return null
  return {
    major: match[1],
    minor: match[2],
    patch: match[3],
    prerelease: prerelease as string[],
  }
}

export function isNewerVersion(candidate: unknown, current: unknown) {
  const next = parseVersion(candidate)
  const installed = parseVersion(current)
  if (!next || !installed) return false
  const compareNumericIdentifiers = (a: string, b: string) =>
    a.length === b.length ? (a === b ? 0 : a > b ? 1 : -1) : a.length > b.length ? 1 : -1
  for (const key of ["major", "minor", "patch"] as const) {
    const comparison = compareNumericIdentifiers(next[key], installed[key])
    if (comparison !== 0) return comparison > 0
  }
  if (next.prerelease.length === 0) return installed.prerelease.length > 0
  if (installed.prerelease.length === 0) return false
  for (let i = 0; i < Math.min(next.prerelease.length, installed.prerelease.length); i++) {
    const a = next.prerelease[i]
    const b = installed.prerelease[i]
    if (a === b) continue
    const aNumeric = /^\d+$/.test(a)
    const bNumeric = /^\d+$/.test(b)
    if (aNumeric && bNumeric) {
      return compareNumericIdentifiers(a, b) > 0
    }
    if (aNumeric !== bNumeric) return !aNumeric
    return a > b
  }
  // 公共前缀完全相同时，标识符更多的预发布版本优先级更高。
  return next.prerelease.length > installed.prerelease.length
}
