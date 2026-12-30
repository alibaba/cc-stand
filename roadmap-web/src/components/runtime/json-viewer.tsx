import CodeMirror from "@uiw/react-codemirror"
import { json } from "@codemirror/lang-json"
import { EditorView } from "@codemirror/view"

/** CodeMirror 只读 JSON 视图；独立文件以便懒加载拆包 */
export default function JsonViewer({ value }: { value: string }) {
  return (
    <CodeMirror
      value={value}
      extensions={[json(), EditorView.lineWrapping]}
      editable={false}
      basicSetup={{
        lineNumbers: false,
        foldGutter: true,
        highlightActiveLine: false,
      }}
      style={{ fontSize: 12 }}
    />
  )
}
