"use client";

import { useEffect, useState, type ReactNode } from "react";
import { reportBootEvent } from "@multica/core/platform/boot-beacon";

/**
 * Server-rendered loading screen. Inline styles keep it visible even when a
 * restricted embedded WebView never executes the client bundle or stalls
 * before locale chunks finish loading.
 */
export function BootLoadingScreen({
  id,
  reason,
}: {
  id?: string;
  reason?: string;
}) {
  useEffect(() => {
    reportBootEvent("loading_screen_shown", { reason: reason ?? "inline" });
  }, [reason]);

  return (
    <div
      id={id}
      data-multica-boot={id ? "pending" : undefined}
      role="status"
      aria-live="polite"
      style={{
        position: "fixed",
        inset: 0,
        zIndex: 2147483646,
        display: "flex",
        alignItems: "center",
        justifyContent: "center",
        padding: 24,
        color: "#a1a1aa",
        fontFamily:
          "system-ui, -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif",
        fontSize: 14,
        lineHeight: 1.5,
        textAlign: "center",
        pointerEvents: "none",
      }}
    >
      正在加载 Multica… · Loading…
    </div>
  );
}

/**
 * Stays visible until the locale bundle has actually rendered the app
 * (AppReadyGate), not merely until React hydrates the root layout. That keeps
 * a stalled locale chunk from turning into a silent black screen.
 */
export function BootPlaceholder() {
  const [ready, setReady] = useState(false);

  useEffect(() => {
    const markReady = () => setReady(true);
    try {
      if ((window as unknown as { __multicaAppReady?: boolean }).__multicaAppReady) {
        markReady();
      }
    } catch {
      // Ignore blocked window storage; event listener below still works.
    }
    window.addEventListener("multica:app-ready", markReady);
    return () => window.removeEventListener("multica:app-ready", markReady);
  }, []);

  useEffect(() => {
    if (ready) reportBootEvent("boot_placeholder_removed");
  }, [ready]);

  if (ready) return null;
  return <BootLoadingScreen id="multica-boot-placeholder" reason="boot-placeholder" />;
}

/** Signals that the app tree inside LocaleBundle has mounted and painted. */
export function AppReadyGate({
  children,
  locale,
}: {
  children: ReactNode;
  locale?: string;
}) {
  useEffect(() => {
    try {
      (window as unknown as { __multicaAppReady?: boolean }).__multicaAppReady = true;
    } catch {
      // The event below is still dispatched.
    }
    reportBootEvent("app_ready", { locale: locale ?? null });
    window.dispatchEvent(new Event("multica:app-ready"));
  }, [locale]);

  return <>{children}</>;
}
