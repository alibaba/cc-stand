import { useEffect, useId, useState } from "react"
import type { Components } from "react-markdown"

/** 按需加载 mermaid 画图；画不出来就把原文显示出来 */
export function MermaidDiagram({ chart }: { chart: string }) {
  const id = `mermaid-${useId().replace(/[^\w-]/g, "")}`
  const [svg, setSvg] = useState("")
  const dark = useDarkTheme()
  useEffect(() => {
    let live = true
    import("mermaid").then(async ({ default: mermaid }) => {
      mermaid.initialize({ startOnLoad: false, theme: dark ? "dark" : "neutral" })
      const result = await mermaid.render(id, chart)
      if (live) setSvg(result.svg)
    }).catch(() => live && setSvg(""))
    return () => { live = false }
  }, [chart, id, dark])
  return svg ? <div className="not-prose my-4 overflow-x-auto" dangerouslySetInnerHTML={{ __html: svg }} /> : <pre>{chart}</pre>
}

/** 跟着 <html> 上的 dark 类走，切换明暗时图重画 */
function useDarkTheme() {
  const read = () => document.documentElement.classList.contains("dark")
  const [dark, setDark] = useState(read)
  useEffect(() => {
    const observer = new MutationObserver(() => setDark(read()))
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ["class"] })
    return () => observer.disconnect()
  }, [])
  return dark
}

/** 给 react-markdown 用：```mermaid 代码块画成图，其余代码块照常 */
export const mermaidPre: Components["pre"] = ({ node, children }) => {
  const code = node?.children[0]
  if (code?.type === "element" && [code.properties.className].flat().includes("language-mermaid")) {
    return <MermaidDiagram chart={code.children.map((child) => child.type === "text" ? child.value : "").join("")} />
  }
  return <pre>{children}</pre>
}
