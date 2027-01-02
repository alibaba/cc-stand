import { createMermaid } from "@mermaid-js/mermaid-base"
import { classDiagram } from "@mermaid-js/diagram-class"
import { er } from "@mermaid-js/diagram-er"
import { flowchart } from "@mermaid-js/diagram-flowchart"
import { gantt } from "@mermaid-js/diagram-gantt"
import { gitGraph } from "@mermaid-js/diagram-gitgraph"
import { mindmap } from "@mermaid-js/diagram-mindmap"
import { pie } from "@mermaid-js/diagram-pie"
import { sequence } from "@mermaid-js/diagram-sequence"
import { state } from "@mermaid-js/diagram-state"

type MermaidInstance = ReturnType<typeof createMermaid>

export interface MermaidRenderOutput {
  svg: string
  width: number | null
  height: number | null
  diagramType?: string
}

const CORE_PLUGINS = [
  flowchart,
  sequence,
  classDiagram,
  state,
  er,
  gantt,
  pie,
  mindmap,
  gitGraph,
] as const

let lightReady: Promise<MermaidInstance> | null = null
let darkReady: Promise<MermaidInstance> | null = null

async function createThemedInstance(dark: boolean): Promise<MermaidInstance> {
  const instance = createMermaid()
  instance.initialize({
    startOnLoad: false,
    securityLevel: "strict",
    theme: dark ? "dark" : "default",
  })
  await instance.registerPlugins([...CORE_PLUGINS])
  return instance
}

function getInstance(dark: boolean): Promise<MermaidInstance> {
  if (dark) {
    darkReady ??= createThemedInstance(true).catch((err) => {
      darkReady = null
      throw err
    })
    return darkReady
  }
  lightReady ??= createThemedInstance(false).catch((err) => {
    lightReady = null
    throw err
  })
  return lightReady
}

export async function renderMermaid(id: string, code: string, dark: boolean): Promise<MermaidRenderOutput> {
  const instance = await getInstance(dark)
  const result = await instance.render(id, code)
  const width = typeof result.width === "number" && Number.isFinite(result.width) && result.width > 0
    ? result.width
    : null
  const height = typeof result.height === "number" && Number.isFinite(result.height) && result.height > 0
    ? result.height
    : null
  return {
    svg: result.svg,
    width,
    height,
    diagramType: result.diagramType,
  }
}
