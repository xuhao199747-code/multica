/**
 * Inline startup diagnostics injected with next/script beforeInteractive.
 * Runs before the app bundle so it can survive a client chunk failure, a
 * module-eval crash, or a WebView whose networking never settles. Also
 * defensively removes any leftover Service Worker + Cache Storage in an
 * embedded iframe (this build registers no SW, but an older deployment on the
 * same origin could have left one behind).
 */
export const BOOT_DIAGNOSTICS_SCRIPT = `(function () {
  if (window.__multicaBootDiagnosticsInstalled) return;
  window.__multicaBootDiagnosticsInstalled = true;

  function withTimeout(value, ms) {
    return new Promise(function (resolve, reject) {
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
        function (error) {
          if (settled) return;
          settled = true;
          clearTimeout(timer);
          reject(error);
        }
      );
    });
  }

  function isEmbedded() {
    try {
      return window.self !== window.top;
    } catch (error) {
      return true;
    }
  }

  function cleanupEmbeddedServiceWorker() {
    if (!isEmbedded()) return;
    try {
      if (
        navigator.serviceWorker &&
        typeof navigator.serviceWorker.getRegistrations === "function"
      ) {
        withTimeout(navigator.serviceWorker.getRegistrations(), 2000)
          .then(function (registrations) {
            if (!registrations) return;
            for (var i = 0; i < registrations.length; i++) {
              try {
                registrations[i].unregister();
              } catch (error) {}
            }
          })
          .catch(function () {});
      }
    } catch (error) {}
    try {
      if (window.caches && typeof window.caches.keys === "function") {
        withTimeout(window.caches.keys(), 2000)
          .then(function (keys) {
            if (!keys) return;
            for (var i = 0; i < keys.length; i++) {
              try {
                var pending = window.caches.delete(keys[i]);
                if (pending && pending.catch) pending.catch(function () {});
              } catch (error) {}
            }
          })
          .catch(function () {});
      }
    } catch (error) {}
  }

  var pendingErrors = [];
  var flushListenerAdded = false;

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
      body.textContent = String(detail).slice(0, 4000);
      var hint = document.createElement("div");
      hint.style.cssText = "color:#a1a1aa;font-size:12px;";
      hint.textContent = "请重新加载页面 / Reload the page";
      el.appendChild(title);
      el.appendChild(meta);
      el.appendChild(body);
      el.appendChild(hint);
    } catch (error) {}
  }

  function report(kind, detail) {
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

  window.addEventListener("error", function (event) {
    if (!event || (!event.error && !event.message)) return;
    var message =
      event.error && (event.error.stack || event.error.message)
        ? event.error.stack || event.error.message
        : String(event.message || event.error);
    if (event.filename) {
      message += "\\n@ " + event.filename + ":" + event.lineno + ":" + event.colno;
    }
    report("JS error", message);
  });

  window.addEventListener("unhandledrejection", function (event) {
    var reason = event ? event.reason : undefined;
    var message =
      reason && (reason.stack || reason.message)
        ? reason.stack || reason.message
        : String(reason);
    report("Unhandled rejection", message);
  });

  cleanupEmbeddedServiceWorker();
})();`;
