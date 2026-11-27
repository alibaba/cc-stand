export function normalizeSearchText(value) {
  return String(value ?? "")
    .normalize("NFKC")
    .toLocaleLowerCase("zh-CN")
    .replace(/[\p{P}\p{S}]+/gu, " ")
    .replace(/\s+/g, " ")
    .trim()
}

export function tokenizeQuery(query) {
  return [...new Set(normalizeSearchText(query).split(" ").filter(Boolean))]
}

export function occurrenceCount(text, term) {
  let count = 0
  let offset = 0
  while ((offset = text.indexOf(term, offset)) !== -1) {
    count += 1
    offset += term.length
  }
  return count
}

export function scoreSearchEntry(entry, terms) {
  if (!terms.length) return -1

  const docTitle = normalizeSearchText(entry.docTitle)
  const title = normalizeSearchText(entry.title)
  const text = normalizeSearchText(entry.text)
  const searchable = `${docTitle} ${title} ${text}`
  if (!terms.every((term) => searchable.includes(term))) return -1

  return terms.reduce((score, term) => {
    if (title === term) score += 120
    else if (title.startsWith(term)) score += 85
    else if (title.includes(term)) score += 65

    if (docTitle === term) score += 100
    else if (docTitle.startsWith(term)) score += 60
    else if (docTitle.includes(term)) score += 45

    if (text.includes(term)) {
      score += 10 + Math.min(occurrenceCount(text, term), 3)
    }
    return score
  }, entry.kind === "document" ? 4 : 0)
}

export function searchDocs(entries, query, limit = 10) {
  const terms = tokenizeQuery(query)
  if (!terms.length) return []

  return entries
    .map((entry, index) => ({
      ...entry,
      score: scoreSearchEntry(entry, terms),
      sourceIndex: index,
      terms,
    }))
    .filter((entry) => entry.score >= 0)
    .sort((left, right) => right.score - left.score || left.sourceIndex - right.sourceIndex)
    .slice(0, limit)
}

export function createSearchSnippet(value, terms, maxLength = 96) {
  const text = String(value ?? "").replace(/\s+/g, " ").trim()
  if (text.length <= maxLength) return text

  const normalized = text.normalize("NFKC").toLocaleLowerCase("zh-CN")
  const firstMatch = terms.reduce((found, term) => {
    const index = normalized.indexOf(term)
    return index === -1 ? found : Math.min(found, index)
  }, Number.POSITIVE_INFINITY)
  const matchIndex = Number.isFinite(firstMatch) ? firstMatch : 0
  const budget = Math.max(maxLength - 2, 1)
  let start = Math.max(0, matchIndex - Math.floor(budget * 0.35))
  let end = Math.min(text.length, start + budget)
  if (end - start < budget) start = Math.max(0, end - budget)

  return `${start > 0 ? "…" : ""}${text.slice(start, end)}${end < text.length ? "…" : ""}`
}

export function escapeHTML(value) {
  return String(value)
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;")
}

export function escapeRegExp(value) {
  return value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")
}

export function highlightSearchText(value, terms) {
  const text = String(value ?? "")
  const patterns = terms.filter(Boolean).map(escapeRegExp).sort((a, b) => b.length - a.length)
  if (!patterns.length) return escapeHTML(text)

  const matcher = new RegExp(`(${patterns.join("|")})`, "gi")
  let result = ""
  let offset = 0
  for (const match of text.matchAll(matcher)) {
    result += escapeHTML(text.slice(offset, match.index))
    result += `<mark>${escapeHTML(match[0])}</mark>`
    offset = match.index + match[0].length
  }
  return result + escapeHTML(text.slice(offset))
}
