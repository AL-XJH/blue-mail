export type SearchableCommand = {
  label: string
  aliases: readonly string[]
}

function normalize(value: string) {
  return value.normalize("NFKC").toLowerCase().trim()
}

// Keep sidebar order for ties. A short alias such as "sent" should beat a
// partial match inside a longer folder name.
export function searchCommands<T extends SearchableCommand>(commands: readonly T[], query: string) {
  const text = normalize(query)
  if (!text) return commands
  const terms = text.split(/\s+/)
  const hits: { command: T; score: number }[] = []
  for (const command of commands) {
    const label = normalize(command.label)
    const fields = [label, ...command.aliases.map(normalize)]
    if (!terms.every((term) => fields.some((field) => field.includes(term)))) continue
    const score = label === text ? 0 : fields.includes(text) ? 1 : label.startsWith(text) ? 2 : 3
    hits.push({ command, score })
  }
  return hits.sort((a, b) => a.score - b.score).map((hit) => hit.command)
}
