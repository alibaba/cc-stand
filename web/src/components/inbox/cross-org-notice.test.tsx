import { cleanup, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it } from "vitest"

import {
  CrossOrgAuthorizeBar,
  EXTERNAL_ORG_SECURITY_HINT,
  ExternalOrgBadge,
  ExternalOrgSecurityNotice,
  isCrossOrgUnauthorized,
} from "@/components/inbox/cross-org-notice"
import { useAppStore } from "@/stores/app-store"
import type { Subscription } from "@/types/api"

function subscription(overrides: Partial<Subscription> = {}): Subscription {
  return {
    id: "external-sub",
    name: "外部伙伴",
    platform: "dingtalkdws",
    source: { type: "user", target: "peer-blocked" },
    mode: "translate_private",
    send_policy: "approval",
    rules: "",
    execution_rules: "",
    reply_rules: "",
    ...overrides,
  } as Subscription
}

const unauthorized = subscription({
  external_org: true,
  ingest_issue: {
    kind: "cross_org_unauthorized",
    message: "跨组织未授权（会话属于其他组织）",
    external_org: true,
    first_seen_at: "2026-08-27T15:05:00+08:00",
    last_seen_at: "2026-08-27T15:06:00+08:00",
  },
})

describe("CrossOrgAuthorizeBar", () => {
  afterEach(cleanup)

  it("stays hidden while ingestion is healthy", () => {
    render(<CrossOrgAuthorizeBar subscription={subscription({ external_org: true })} />)
    expect(screen.queryByRole("alert")).toBeNull()
  })

  it("takes users to the connector in settings without granting anything itself", async () => {
    useAppStore.setState({ settingsRequest: null })
    render(<CrossOrgAuthorizeBar subscription={unauthorized} />)

    const alert = screen.getByRole("alert")
    expect(alert.textContent).toContain("跨组织未授权，消息暂时拉不到")
    expect(alert.textContent).toContain("跨组织未授权（会话属于其他组织）")
    expect(alert.textContent).toContain("授权在设置的钉钉连接里发起")
    expect(alert.textContent).toContain("自动补齐")
    expect(alert.textContent).not.toContain("订阅")
    expect(screen.queryByRole("checkbox")).toBeNull()
    expect(alert.textContent).not.toContain("一键")

    // 唯一的按钮只负责打开设置里的钉钉连接
    await userEvent.click(screen.getByRole("button", { name: "去钉钉连接里修复 ›" }))
    expect(useAppStore.getState().settingsRequest).toBe("connectors")
  })

  it("falls back to the generic first line when the issue carries no message", () => {
    const sub = subscription({
      external_org: true,
      ingest_issue: {
        kind: "cross_org_unauthorized",
        first_seen_at: "2026-08-27T15:05:00+08:00",
        last_seen_at: "2026-08-27T15:06:00+08:00",
      },
    })
    render(<CrossOrgAuthorizeBar subscription={sub} />)
    expect(screen.getByRole("alert").textContent).toContain("跨组织未授权（会话属于其他组织）")
  })
})

describe("ExternalOrgSecurityNotice", () => {
  afterEach(cleanup)

  it("keeps warning about data safety after authorization succeeds", () => {
    render(<ExternalOrgSecurityNotice subscription={subscription({ external_org: true })} />)
    expect(screen.getByText(new RegExp(EXTERNAL_ORG_SECURITY_HINT))).toBeInTheDocument()
    expect(screen.getByText(/agent 上下文/)).toBeInTheDocument()
  })

  it("stays out of ordinary conversations", () => {
    const { container } = render(<ExternalOrgSecurityNotice subscription={subscription()} />)
    expect(container).toBeEmptyDOMElement()
  })

  it("defers to the authorization bar while still unauthorized", () => {
    const { container } = render(<ExternalOrgSecurityNotice subscription={unauthorized} />)
    expect(container).toBeEmptyDOMElement()
  })
})

describe("ExternalOrgBadge", () => {
  afterEach(cleanup)

  it("labels the conversation as external", () => {
    render(<ExternalOrgBadge />)
    expect(screen.getByText("外部组织")).toBeInTheDocument()
  })
})

describe("isCrossOrgUnauthorized", () => {
  it("only matches the cross-org authorization issue", () => {
    expect(isCrossOrgUnauthorized({ ingest_issue: undefined })).toBe(false)
    expect(
      isCrossOrgUnauthorized({
        ingest_issue: {
          kind: "other_kind",
          first_seen_at: "2026-08-27T15:05:00+08:00",
          last_seen_at: "2026-08-27T15:05:00+08:00",
        },
      }),
    ).toBe(false)
    expect(isCrossOrgUnauthorized(unauthorized)).toBe(true)
  })
})
