/**
 * Raw inline startup diagnostics rendered as a real <script> in the document
 * (not next/script queued payload, which requires the React/Next runtime to
 * execute). Runs unconditionally before app chunks load: reports lifecycle +
 * errors to /api/client-boot-beacon, captures resource 404/block errors,
 * React hydration mismatch console errors, and defensively removes any legacy
 * Service Worker + Cache Storage in an embedded iframe.
 */
export function buildBootDiagnosticsScript(version: string): string {
  const versionLiteral = JSON.stringify(version || "unknown");
  return `(function () {
  var VERSION = ${versionLiteral};
  if (window.__multicaBootDiagnosticsInstalled) return;
  window.__multicaBootDiagnosticsInstalled = true;
  var session = "boot-" + Date.now().toString(36) + "-" + Math.random().toString(36).slice(2, 10);
  var lastStage = "script_executed";
  var failedResources = [];

  function truncate(value, max) {
    var text = value == null ? "" : String(value);
    return text.length > max ? text.slice(0, max) + "…" : text;
  }

  function safeStringify(value) {
    try {
      return JSON.stringify(value);
    } catch (error) {
      try {
        return String(value);
      } catch (nested) {
        return "unserializable";
      }
    }
  }

  function isEmbedded() {
    try {
      return window.self !== window.top;
    } catch (error) {
      return true;
    }
  }

  function send(event, detail) {
    try {
      var payload = safeStringify({
        session: session,
        event: event,
        detail: detail,
        url: String(window.location && window.location.href ? window.location.href : ""),
        version: VERSION,
        embedded: isEmbedded(),
        ts: Date.now(),
      });
      var sent = false;
      try {
        if (navigator.sendBeacon) {
          sent = navigator.sendBeacon(
            "/api/client-boot-beacon",
            new Blob([payload], { type: "application/json" })
          );
        }
      } catch (error) {}
      if (!sent && typeof fetch === "function") {
        try {
          fetch("/api/client-boot-beacon", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: payload,
            credentials: "omit",
            keepalive: true,
          }).catch(function () {});
        } catch (error) {}
      }
    } catch (error) {}
  }

  window.__multicaBootReport = function (event, detail) {
    lastStage = String(event || "event");
    send(lastStage, detail);
  };

  window.__multicaBootReport("script_executed", {
    readyState: document.readyState,
    embedded: isEmbedded(),
    userAgent: truncate(navigator.userAgent, 240),
    referrer: truncate(document.referrer || "", 200),
  });

  function withTimeout(value, ms) {
    return new Promise(function (resolve) {
      var settled = false;
      var timer = setTimeout(function () {
        if (settled) return;
        settled = true;
        resolve(null);
      }, ms);
      Promise.resolve(value).then(
        function (result) {
          if (settled) return;
          settled = true;
          clearTimeout(timer);
          resolve(result);
        },
        function () {
          if (settled) return;
          settled = true;
          clearTimeout(timer);
          resolve(null);
        }
      );
    });
  }

  function cleanupEmbeddedServiceWorker() {
    if (!isEmbedded()) return;
    try {
      if (
        navigator.serviceWorker &&
        typeof navigator.serviceWorker.getRegistrations === "function"
      ) {
        withTimeout(navigator.serviceWorker.getRegistrations(), 2000).then(function (registrations) {
          if (!registrations || registrations.length === 0) return;
          for (var i = 0; i < registrations.length; i++) {
            try {
              registrations[i].unregister();
            } catch (error) {}
          }
          window.__multicaBootReport("service_worker_unregistered", {
            count: registrations.length,
          });
        });
      }
    } catch (error) {}
    try {
      if (window.caches && typeof window.caches.keys === "function") {
        withTimeout(window.caches.keys(), 2000).then(function (keys) {
          if (!keys || keys.length === 0) return;
          for (var i = 0; i < keys.length; i++) {
            try {
              var pending = window.caches.delete(keys[i]);
              if (pending && pending.catch) pending.catch(function () {});
            } catch (error) {}
          }
          window.__multicaBootReport("cache_storage_cleared", { count: keys.length });
        });
      }
    } catch (error) {}
  }

  var pendingErrors = [];
  var flushListenerAdded = false;

  // Chrome surfaces a ResizeObserver loop as a window "error" event even
  // though the browser resumes delivery on the next frame. The analytics
  // layer drops the same message as benign noise
  // (packages/core/analytics/benign-exceptions.ts); startup diagnostics must
  // not turn it into a blocking failure screen.
  var BENIGN_ERROR_PATTERN = /ResizeObserver loop/i;

  function isBenignErrorMessage(message) {
    return BENIGN_ERROR_PATTERN.test(String(message || ""));
  }

  function clearBootErrorOverlay() {
    try {
      var existing = document.getElementById("multica-boot-error");
      if (existing && existing.parentNode) existing.parentNode.removeChild(existing);
    } catch (error) {}
  }

  function ensureOverlay() {
    var id = "multica-boot-error";
    var existing = document.getElementById(id);
    if (existing) return existing;
    var el = document.createElement("div");
    el.id = id;
    el.setAttribute("role", "alert");
    el.setAttribute("data-multica-boot-error", "1");
    el.style.cssText =
      "position:fixed;inset:0;z-index:2147483647;display:flex;flex-direction:column;" +
      "gap:12px;align-items:center;justify-content:center;padding:24px;" +
      "background:rgba(9,9,11,0.96);color:#fafafa;text-align:center;" +
      "font-family:system-ui,-apple-system,BlinkMacSystemFont,'Segoe UI',sans-serif;" +
      "font-size:13px;line-height:1.55;overflow:auto;";
    (document.body || document.documentElement).appendChild(el);
    return el;
  }

  function renderError(kind, detail) {
    try {
      var el = ensureOverlay();
      el.textContent = "";
      var title = document.createElement("div");
      title.style.cssText = "font-size:16px;font-weight:600;";
      title.textContent = "Multica 启动失败 · Startup failed";
      var meta = document.createElement("div");
      meta.style.cssText = "color:#d4d4d8;font-size:12px;";
      meta.textContent = kind;
      var body = document.createElement("div");
      body.style.cssText =
        "max-width:min(720px,90vw);white-space:pre-wrap;word-break:break-word;" +
        "font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:12px;" +
        "color:#fca5a5;text-align:left;";
      body.textContent = truncate(detail, 4000);
      var hint = document.createElement("div");
      hint.style.cssText = "color:#a1a1aa;font-size:12px;";
      hint.textContent = "请重新加载页面 / Reload the page";
      el.appendChild(title);
      el.appendChild(meta);
      el.appendChild(body);
      el.appendChild(hint);
    } catch (error) {}
  }

  function reportError(kind, detail) {
    // The overlay is a startup-failure screen. Once the app tree has mounted
    // (AppReadyGate sets __multicaAppReady and dispatches multica:app-ready),
    // later transient errors are still beaconed but must not block the UI.
    if (window.__multicaAppReady === true) return;
    if (!document.body) {
      pendingErrors.push([kind, detail]);
      if (!flushListenerAdded) {
        flushListenerAdded = true;
        document.addEventListener("DOMContentLoaded", function () {
          var queue = pendingErrors.slice();
          pendingErrors = [];
          for (var i = 0; i < queue.length; i++) {
            renderError(queue[i][0], queue[i][1]);
          }
        });
      }
      return;
    }
    renderError(kind, detail);
  }

  document.addEventListener("DOMContentLoaded", function () {
    window.__multicaBootReport("dom_content_loaded", { readyState: document.readyState });
  });

  window.addEventListener("multica:app-ready", function () {
    pendingErrors = [];
    clearBootErrorOverlay();
  });

  window.addEventListener(
    "load",
    function () {
      var resources = [];
      try {
        resources = performance.getEntriesByType("resource") || [];
      } catch (error) {}
      var scripts = 0;
      try {
        scripts = performance.getEntriesByType("resource").filter(function (entry) {
          return /\\\\.js(\\\\?|$)/.test(entry.name || "");
        }).length;
      } catch (error) {}
      window.__multicaBootReport("window_loaded", {
        readyState: document.readyState,
        resourceCount: resources.length,
        scriptCount: scripts,
        failedResources: failedResources.slice(0, 20),
      });
    },
    { once: true }
  );

  window.addEventListener(
    "error",
    function (event) {
      var target = event && event.target;
      if (target && target !== window && target.tagName) {
        var tag = String(target.tagName).toLowerCase();
        if (tag === "script" || tag === "link") {
          var url = target.src || target.href || "";
          failedResources.push(tag + ":" + truncate(url, 300));
          window.__multicaBootReport("resource_error", { tag: tag, url: url });
        }
        return;
      }
      if (!event || (!event.error && !event.message)) return;
      var message =
        event.error && (event.error.stack || event.error.message)
          ? event.error.stack || event.error.message
          : String(event.message || event.error);
      if (isBenignErrorMessage(message)) return;
      if (/minified react error #(418|423|425)|hydration failed|hydrating/i.test(message)) {
        window.__multicaBootReport("hydration_error", {
          message: truncate(message, 1600),
          source: truncate(event.filename || "", 300),
          lineno: event.lineno || 0,
          colno: event.colno || 0,
        });
        return;
      }
      reportError("JS error", message);
      window.__multicaBootReport("window_error", {
        message: truncate(message, 1600),
        source: truncate(event.filename || "", 300),
        lineno: event.lineno || 0,
        colno: event.colno || 0,
      });
    },
    true
  );

  window.addEventListener("unhandledrejection", function (event) {
    var reason = event ? event.reason : undefined;
    var message =
      reason && (reason.stack || reason.message)
        ? reason.stack || reason.message
        : String(reason);
    if (isBenignErrorMessage(message)) return;
    reportError("Unhandled rejection", message);
    window.__multicaBootReport("unhandled_rejection", {
      message: truncate(message, 1600),
    });
  });

  try {
    var originalConsoleError = console.error;
    if (typeof originalConsoleError === "function") {
      console.error = function () {
        try {
          var text = Array.prototype.map
            .call(arguments, function (arg) {
              return arg && arg.stack ? arg.stack : String(arg);
            })
            .join(" ");
          if (/hydrat|did not match|server rendered HTML|minified react error #(418|423|425)/i.test(text)) {
            window.__multicaBootReport("hydration_mismatch", {
              message: truncate(text, 1600),
            });
          }
        } catch (error) {}
        return originalConsoleError.apply(console, arguments);
      };
    }
  } catch (error) {}

  cleanupEmbeddedServiceWorker();
})();`;
}
