import { describe, expect, test } from "bun:test";
import { isAndroidToolName } from "../src/opencode";

describe("isAndroidToolName", () => {
  test("matches android MCP tools and excludes android_lease helpers", () => {
    expect(isAndroidToolName("android_tap")).toBe(true);
    expect(isAndroidToolName("android_snapshot")).toBe(true);
    expect(isAndroidToolName("tools.android.tap")).toBe(true);
    expect(isAndroidToolName("mcp_android_use_tap")).toBe(true);

    expect(isAndroidToolName("android_lease_status")).toBe(false);
    expect(isAndroidToolName("android_lease_release")).toBe(false);
    expect(isAndroidToolName("chrome_navigate_page")).toBe(false);
    expect(isAndroidToolName("bash")).toBe(false);
  });
});
