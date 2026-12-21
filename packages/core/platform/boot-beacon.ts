import type { BootBeaconWindow } from "./boot-beacon-types";

/**
 * Browser startup diagnostics. The inline early script installs
 * window.__multicaBootReport; this helper calls it when present so every event
 * shares the early script's session id/marker. If the inline script was
 * blocked, fall back to a best-effort beacon directly.
 */
const fallbackSession = `boot-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;

function safeDetail(detail: unknown): unknown {
  if (detail === undefined) return undefined;
  try {
    return JSON.parse(JSON.stringify(detail));
  } catch {
    return String(detail);
  }
}

function isEmbedded(): boolean {
  try {
    return window.self !== window.top;
  } catch {
    return true;
  }
}

export function reportBootEvent(event: string, detail?: unknown): void {
  if (typeof window === "undefined" || typeof document === "undefined") return;
  try {
    const reporter = (window as unknown as BootBeaconWindow).__multicaBootReport;
    if (typeof reporter === "function") {
      reporter(event, detail);
      return;
    }
  } catch {
    // Fall through to the direct beacon below.
  }
  try {
    const payload = JSON.stringify({
      session: fallbackSession,
      event,
      detail: safeDetail(detail),
      url: window.location?.href ?? "",
      version: "",
      embedded: isEmbedded(),
      ts: Date.now(),
    });
    const blob = new Blob([payload], { type: "application/json" });
    if (typeof navigator !== "undefined" && navigator.sendBeacon) {
      if (navigator.sendBeacon("/api/client-boot-beacon", blob)) return;
    }
    if (typeof fetch === "function") {
      void fetch("/api/client-boot-beacon", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: payload,
        credentials: "omit",
        keepalive: true,
      }).catch(() => {});
    }
  } catch {
    // Diagnostics must never break the app.
  }
}
