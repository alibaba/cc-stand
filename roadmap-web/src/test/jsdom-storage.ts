// Node >= 25 installs a lazy `localStorage` global whose getter throws unless
// --localstorage-file was passed. Vitest's jsdom environment skips keys Node
// already owns, so jsdom's own Storage never lands on window or globalThis and
// every `localStorage.getItem` in the app fails. Node versions without the
// global (CI runs 20) keep their jsdom Storage; this is a no-op there.
const existing = Object.getOwnPropertyDescriptor(globalThis, "localStorage")
if (existing && !("value" in existing)) {
  const items = new Map<string, string>()
  const storage = {
    get length() {
      return items.size
    },
    key: (i: number) => [...items.keys()][i] ?? null,
    getItem: (k: string) => items.get(String(k)) ?? null,
    setItem: (k: string, v: string) => void items.set(String(k), String(v)),
    removeItem: (k: string) => void items.delete(String(k)),
    clear: () => items.clear(),
  }
  for (const target of [globalThis, globalThis.window]) {
    Object.defineProperty(target, "localStorage", {
      value: storage,
      configurable: true,
      writable: true,
    })
  }
}
