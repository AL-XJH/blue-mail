// node scripts/misans-ui.mjs <MiSans package's lib/Normal directory>
// Keep frequent Chinese characters, Latin and punctuation, then include the rarer
// ranges used by the interface. Other text falls back to the system font.
import { globSync, readFileSync, writeFileSync, copyFileSync, mkdirSync } from "node:fs"
import { join } from "node:path"
const source = process.argv[2]
if (!source) throw new Error("Expected the MiSans package's lib/Normal directory")
const dest = "public/fonts/misans"
const chars = new Set()
for (const file of globSync("src/**/*.{tsx,ts}")) {
  if (file.includes(".test.")) continue
  for (const c of readFileSync(file, "utf8")) chars.add(c.codePointAt(0))
}
if (!chars.size) throw new Error("Run this script from apps/web")
const css = readFileSync(join(source, "MiSansVF.min.css"), "utf8")
const license = readFileSync(join(source, "../../LICENSE"), "utf8").replaceAll("\r\n", "\n")
const faces = css.match(/@font-face\{[^}]+\}/g)
if (!faces?.length) throw new Error("No MiSans VF rules")
mkdirSync(dest, { recursive: true })
const rules = [
  "/* Blue Mail modified the MiSans VF stylesheet to select UI ranges. Font files are unchanged. */",
]
for (const face of faces) {
  const name = face.match(/url\('(MiSansVF\.\w+\.(\d+)\.woff2)'\)/)
  if (!name) throw new Error("Unexpected font URL")
  const [, file, part] = name
  let rule = face
  if (Number(part) >= 12 && Number(part) < 50) {
    const ranges = face.match(/U\+[\da-f]+(?:-[\da-f]+)?/gi).filter((range) => {
      const [start, end = start] = range
        .slice(2)
        .split("-")
        .map((x) => parseInt(x, 16))
      for (let n = start; n <= end; n++) if (chars.has(n)) return true
      return false
    })
    if (!ranges.length) continue
    rule = face.replace(/unicode-range:[^;}]+/, "unicode-range:" + ranges.join(","))
  }
  copyFileSync(join(source, file), join(dest, file))
  rules.push(rule)
}
writeFileSync(join(dest, "MiSansVF.min.css"), rules.join("\n") + "\n")
writeFileSync(join(dest, "LICENSE"), license)
