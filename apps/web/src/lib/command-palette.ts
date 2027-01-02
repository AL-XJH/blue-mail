export type SearchableCommand = {
  label: string
  aliases: readonly string[]
}

function normalize(value: string) {
  return value.normalize("NFKC").toLowerCase().replace(/ς/g, "σ").trim()
}

// Keep sidebar order for ties. A short alias such as "sent" should beat a
// partial match inside a longer folder name.
export function searchCommands<T extends SearchableCommand>(commands: readonly T[], query: string) {
  return createCommandSearch(commands)(query)
}

export function createCommandSearch<T extends SearchableCommand>(commands: readonly T[]) {
  let index: { label: string; fields: string[] }[] | undefined
  let previous: { text: string; positions: number[] } | undefined
  let firstTerm: { text: string; positions: number[] } | undefined
  return (query: string) => {
    const text = normalize(query)
    if (!text) {
      index = undefined
      previous = undefined
      firstTerm = undefined
      return commands
    }
    index ??= commands.map((command) => {
      const label = normalize(command.label)
      return { label, fields: [label, ...command.aliases.map(normalize)] }
    })
    const terms = text.split(/\s+/)
    // 后续词改写时，从首词的完整候选重新筛选，不沿用上次最终命中。
    if (commands.length >= 64 && terms.length > 1 && terms[0].length <= 64) {
      if (firstTerm?.text !== terms[0]) {
        const positions: number[] = []
        index.forEach(({ fields }, position) => {
          if (fields.some((field) => field.includes(terms[0]))) positions.push(position)
        })
        firstTerm = { text: terms[0], positions }
      }
    } else firstTerm = undefined
    const remainingTerms = firstTerm ? terms.slice(1) : terms
    const hits: [T[], T[], T[], T[]] = [[], [], [], []]
    const cacheable = commands.length >= 64 && terms.length === 1 && text.length <= 64
    const positions =
      cacheable && previous && text.length > previous.text.length && text.startsWith(previous.text)
        ? previous.positions
        : (firstTerm?.positions ?? index.keys())
    const matches: number[] | undefined = cacheable ? [] : undefined
    for (const position of positions) {
      const command = commands[position]
      const { label, fields } = index[position]
      if (!remainingTerms.every((term) => fields.some((field) => field.includes(term)))) continue
      matches?.push(position)
      const score = label === text ? 0 : fields.includes(text) ? 1 : label.startsWith(text) ? 2 : 3
      hits[score].push(command)
    }
    previous = matches ? { text, positions: matches } : undefined
    return hits.flat()
  }
}
