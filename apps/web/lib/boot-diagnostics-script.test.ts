// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";
import { buildBootDiagnosticsScript } from "./boot-diagnostics-script";

const script = buildBootDiagnosticsScript("v-test");

function installBootScript() {
  new Function(script)();
}

function dispatchWindowError(message: string) {
  window.dispatchEvent(new ErrorEvent("error", { message }));
}

function bootOverlay() {
  return document.getElementById("multica-boot-error");
}

describe("boot diagnostics script", () => {
  beforeEach(() => {
    document.body.innerHTML = "";
    const bootWindow = window as unknown as Record<string, unknown>;
    delete bootWindow.__multicaBootDiagnosticsInstalled;
    delete bootWindow.__multicaBootReport;
    delete bootWindow.__multicaAppReady;
    Object.defineProperty(navigator, "sendBeacon", {
      value: vi.fn(() => true),
      configurable: true,
    });
  });

  it("is syntactically valid and installs global error handlers", () => {
    expect(() => new Function(script)).not.toThrow();
    expect(script).toContain('"error"');
    expect(script).toContain('"unhandledrejection"');
    expect(script).toContain("getRegistrations");
    expect(script).toContain("caches.keys");
  });

  it("reports boot events unconditionally without a visible watermark", () => {
    expect(() => new Function(script)).not.toThrow();
    expect(script).not.toContain("multica-boot-marker");
    expect(script).toContain("__multicaBootReport");
    expect(script).toContain("/api/client-boot-beacon");
    expect(script).toContain("script_executed");
    expect(script).toContain("hydration_mismatch");
    expect(script).toContain("resource_error");
    expect(script).toContain('"v-test"');
  });

  it("ignores benign ResizeObserver loop noise instead of blocking the page", () => {
    installBootScript();
    dispatchWindowError("ResizeObserver loop completed with undelivered notifications.");
    expect(bootOverlay()).toBeNull();

    const rejection = new Event("unhandledrejection") as Event & { reason?: unknown };
    rejection.reason = new Error("ResizeObserver loop limit exceeded");
    window.dispatchEvent(rejection);
    expect(bootOverlay()).toBeNull();
  });

  it("shows the startup-failure overlay for a real JS error during startup", () => {
    installBootScript();
    dispatchWindowError("TypeError: boot chunk failed");
    expect(bootOverlay()).not.toBeNull();
    expect(bootOverlay()?.textContent).toContain("Startup failed");
  });

  it("does not block a running app for errors that arrive after app-ready", () => {
    installBootScript();
    const bootWindow = window as unknown as Record<string, unknown>;
    bootWindow.__multicaAppReady = true;
    window.dispatchEvent(new Event("multica:app-ready"));

    dispatchWindowError("TypeError: transient runtime error");
    expect(bootOverlay()).toBeNull();
  });

  it("clears a startup-failure overlay once the app reports ready", () => {
    installBootScript();
    dispatchWindowError("TypeError: boot hiccup");
    expect(bootOverlay()).not.toBeNull();

    const bootWindow = window as unknown as Record<string, unknown>;
    bootWindow.__multicaAppReady = true;
    window.dispatchEvent(new Event("multica:app-ready"));
    expect(bootOverlay()).toBeNull();
  });
});
