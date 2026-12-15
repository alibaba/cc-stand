export function fetchResponse(path: string, init?: RequestInit) {
  return fetch(path, init)
}

export function openEventStream(url: string) {
  return new EventSource(url)
}
