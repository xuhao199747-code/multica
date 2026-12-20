import { cookieAttributes } from "@multica/core/platform/cookie-attributes";

const COOKIE_NAME = "multica_logged_in";

export function setLoggedInCookie() {
  document.cookie = `${COOKIE_NAME}=1; path=/; max-age=31536000; ${cookieAttributes()}`;
}

export function clearLoggedInCookie() {
  document.cookie = `${COOKIE_NAME}=; path=/; max-age=0; ${cookieAttributes()}`;
}
