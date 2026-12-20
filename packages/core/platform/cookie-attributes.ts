// SameSite policy for browser-written cookies (the login hint, last workspace,
// locale, signup attribution). The server reads COOKIE_SAMESITE directly; the
// web layout passes the same runtime value into the client through
// configureCookieSameSite so both sides stay aligned when a deployment embeds
// the app in a cross-site iframe (COOKIE_SAMESITE=none).
export type CookieSameSiteSetting = "strict" | "lax" | "none";

let currentCookieSameSite: CookieSameSiteSetting = "lax";

export function resolveCookieSameSiteSetting(
  raw: string | undefined,
  fallback: CookieSameSiteSetting = "lax",
): CookieSameSiteSetting {
  switch (raw?.trim().toLowerCase()) {
    case "strict":
      return "strict";
    case "lax":
      return "lax";
    case "none":
      return "none";
    default:
      return fallback;
  }
}

export function configureCookieSameSite(setting: CookieSameSiteSetting): void {
  currentCookieSameSite = setting;
}

export function getCookieSameSite(): CookieSameSiteSetting {
  return currentCookieSameSite;
}

/**
 * Returns the `SameSite=...` attribute plus `; Secure` whenever the deployment
 * requires it: always for SameSite=None (browsers reject None without Secure),
 * or on HTTPS when the caller opts into HTTPS-only cookies.
 */
export function cookieAttributes(
  options: { secureOnHttps?: boolean } = {},
): string {
  const name =
    currentCookieSameSite === "none"
      ? "None"
      : currentCookieSameSite === "strict"
        ? "Strict"
        : "Lax";
  const secure =
    currentCookieSameSite === "none" ||
    (options.secureOnHttps === true &&
      typeof location !== "undefined" &&
      location.protocol === "https:");
  return `SameSite=${name}${secure ? "; Secure" : ""}`;
}
