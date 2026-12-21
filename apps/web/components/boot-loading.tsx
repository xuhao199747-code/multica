"use client";

import { useEffect, useState } from "react";

/**
 * Server-rendered loading screen. Inline styles keep it visible even when a
 * restricted embedded WebView never executes the client bundle or stalls
 * before locale chunks finish loading. Removed from the tree once the client
 * mounts (BootPlaceholder), so a later black screen proves React mounted and
 * something downstream hung instead of the JS never running.
 */
export function BootLoadingScreen({ id }: { id?: string }) {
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

export function BootPlaceholder() {
  const [mounted, setMounted] = useState(false);

  useEffect(() => {
    setMounted(true);
  }, []);

  if (mounted) return null;
  return <BootLoadingScreen id="multica-boot-placeholder" />;
}
