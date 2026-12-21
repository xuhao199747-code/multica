import { describe, expect, it } from "vitest";
import { buildBootDiagnosticsScript } from "./boot-diagnostics-script";

const script = buildBootDiagnosticsScript("v-test");

describe("boot diagnostics script", () => {
  it("is syntactically valid and installs global error handlers", () => {
    expect(() => new Function(script)).not.toThrow();
    expect(script).toContain('"error"');
    expect(script).toContain('"unhandledrejection"');
    expect(script).toContain("getRegistrations");
    expect(script).toContain("caches.keys");
  });

  it("installs the marker and reports boot events unconditionally", () => {
    expect(() => new Function(script)).not.toThrow();
    expect(script).toContain("multica-boot-marker");
    expect(script).toContain("__multicaBootReport");
    expect(script).toContain("/api/client-boot-beacon");
    expect(script).toContain("script_executed");
    expect(script).toContain("hydration_mismatch");
    expect(script).toContain("resource_error");
    expect(script).toContain('"v-test"');
  });
});
