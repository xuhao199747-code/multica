import { cookieAttributes } from "@multica/core/platform/cookie-attributes";

const COOKIE_NAME = "multica_logged_in";

export function setLoggedInCookie() {
  try {
    document.cookie = `${COOKIE_NAME}=1; path=/; max-age=31536000; ${cookieAttributes()}`;
  } catch {
    // Cookie writes can be rejected inside a restricted iframe.
  }
}

export function clearLoggedInCookie() {
  try {
    document.cookie = `${COOKIE_NAME}=; path=/; max-age=0; ${cookieAttributes()}`;
  } catch {
    // Cookie writes can be rejected inside a restricted iframe.
  }
}
