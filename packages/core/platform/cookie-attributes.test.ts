// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";
import {
  configureCookieSameSite,
  cookieAttributes,
  resolveCookieSameSiteSetting,
} from "./cookie-attributes";

afterEach(() => configureCookieSameSite("lax"));

describe("cookieAttributes", () => {
  it("keeps the historical Lax default", () => {
    configureCookieSameSite("lax");
    expect(cookieAttributes()).toBe("SameSite=Lax");
  });

  it("supports Strict", () => {
    configureCookieSameSite("strict");
    expect(cookieAttributes()).toBe("SameSite=Strict");
  });

  it("uses None + Secure for cross-site embedding", () => {
    configureCookieSameSite("none");
    expect(cookieAttributes()).toBe("SameSite=None; Secure");
    expect(cookieAttributes({ secureOnHttps: true })).toBe(
      "SameSite=None; Secure",
    );
  });

  it("adds Secure on HTTPS only when requested", () => {
    configureCookieSameSite("lax");
    expect(cookieAttributes({ secureOnHttps: true })).toBe("SameSite=Lax");
  });
});

describe("resolveCookieSameSiteSetting", () => {
  it.each([
    ["none", "none"],
    [" NONE ", "none"],
    ["strict", "strict"],
    ["lax", "lax"],
    ["", "lax"],
    ["bogus", "lax"],
    [undefined, "lax"],
  ] as const)("maps %j to %s", (raw, expected) => {
    expect(resolveCookieSameSiteSetting(raw)).toBe(expected);
  });
});
