import type { LocaleAdapter, SupportedLocale } from "./types";
import { cookieAttributes } from "../platform/cookie-attributes";

export const LOCALE_COOKIE = "multica-locale";
const COOKIE_MAX_AGE = 60 * 60 * 24 * 365;

// Web-only adapter: persists via document.cookie so the Next.js proxy can
// read the active locale on the next request. Desktop has no server-side
// proxy and must use createDesktopLocaleAdapter (apps/desktop/.../i18n-adapter)
// which persists via window.localStorage instead.
export function createBrowserCookieLocaleAdapter(): LocaleAdapter {
  return {
    getUserChoice() {
      if (typeof document === "undefined") return null;
      try {
        const m = document.cookie.match(
          new RegExp(`(?:^|;\\s*)${LOCALE_COOKIE}=([^;]+)`),
        );
        const value = m?.[1];
        return value ? decodeURIComponent(value) : null;
      } catch {
        return null;
      }
    },
    getSystemPreferences() {
      if (typeof navigator === "undefined") return [];
      return [...navigator.languages];
    },
    persist(locale: SupportedLocale) {
      if (typeof document === "undefined") return;
      try {
        document.cookie =
          `${LOCALE_COOKIE}=${encodeURIComponent(locale)};` +
          `path=/;max-age=${COOKIE_MAX_AGE};${cookieAttributes({ secureOnHttps: true })}`;
      } catch {
        // Cookie writes can be rejected inside a restricted iframe.
      }
    },
  };
}
