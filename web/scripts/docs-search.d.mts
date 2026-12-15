export function searchDocs<T extends { docTitle: string; title: string; text: string }>(
  entries: T[], query: string, limit?: number,
): Array<T & { terms: string[] }>
export function createSearchSnippet(text: string, terms: string[], maxLength?: number): string
