import { describe, expect, it } from "vitest"

import {
  SEND_POLICY_FILTERS,
  SEND_POLICY_OPTIONS,
} from "@/lib/labels"

describe("cc-stand agent boundary", () => {
  it("derives from SEND_POLICY_OPTIONS so policy copy has a single source", () => {
    expect(SEND_POLICY_FILTERS[0]).toEqual({ key: "all", label: "全部" })
    expect(SEND_POLICY_FILTERS.slice(1)).toEqual(
      SEND_POLICY_OPTIONS.map(({ value, label, description }) => ({
        key: value,
        label,
        description,
      })),
    )
  })
})
