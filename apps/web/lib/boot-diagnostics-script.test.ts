import { describe, expect, it } from "vitest";
import { BOOT_DIAGNOSTICS_SCRIPT } from "./boot-diagnostics-script";

describe("BOOT_DIAGNOSTICS_SCRIPT", () => {
  it("is syntactically valid and installs global error handlers", () => {
    expect(() => new Function(BOOT_DIAGNOSTICS_SCRIPT)).not.toThrow();
    expect(BOOT_DIAGNOSTICS_SCRIPT).toContain('addEventListener("error"');
    expect(BOOT_DIAGNOSTICS_SCRIPT).toContain('addEventListener("unhandledrejection"');
    expect(BOOT_DIAGNOSTICS_SCRIPT).toContain("getRegistrations");
    expect(BOOT_DIAGNOSTICS_SCRIPT).toContain("caches.keys");
  });
});
