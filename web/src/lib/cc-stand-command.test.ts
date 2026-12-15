import { describe, expect, it } from "vitest"
import { ccStandArguments, ccStandCommandDisplay } from "./cc-stand-command"

describe("cc-stand tool presentation", () => {
  it.each([
    '/demo/cc-stand --context-file /demo/sub/context.json ignore "已有同事处理，无需介入"',
    '"/demo tools/cc-stand" --config "demo config.yaml" --context-file="/demo sub/context.json" ignore "已有同事处理，无需介入"',
    'env MODE=proxy command cc-stand --context-file /demo/context.json ignore "已有同事处理，无需介入"',
    '"C:\\Program Files\\cc-stand.exe" --context-file "C:\\demo sub\\context.json" ignore "已有同事处理，无需介入"',
  ])("summarizes an invocation without exposing its paths: %s", (command) => {
    expect(ccStandCommandDisplay(command)).toEqual({ label: "忽略本轮", detail: "已有同事处理，无需介入" })
  })

  it("keeps quoting and Mission arguments intact", () => {
    expect(ccStandArguments(`cc-stand --context-file '/demo/sub'"'"'s file.json' mission show mission-1`)).toEqual(["mission", "show", "mission-1"])
    expect(ccStandArguments('"$CC_STAND_BIN" mission list')).toEqual(["mission", "list"])
    expect(ccStandCommandDisplay('cc-stand reply --stdin')).toEqual({ label: "提交回复", detail: "cc-stand reply" })
  })

  it("keeps unknown subcommands generic", () => {
    expect(ccStandCommandDisplay("cc-stand constructor")).toEqual({ label: "运行命令", detail: "cc-stand constructor" })
  })

  it.each([
    'echo "cc-stand ignore reason"',
    'rg "cc-stand ignore" README.md',
    'cc-stand ignore reason && rm file',
    'cc-stand ignore reason\ncc-stand reply hello',
    'cc-stand --context-file ignore',
    'cc-stand --unknown value ignore reason',
    'cc-stand ignore "unfinished',
    'cc-standish ignore reason',
  ])("keeps ambiguous or compound commands generic: %s", (command) => {
    expect(ccStandArguments(command)).toBeUndefined()
  })
})
