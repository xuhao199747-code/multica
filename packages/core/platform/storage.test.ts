// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { defaultStorage } from "./storage";

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
});

it("enumerates stored entries rather than the Storage implementation's methods", () => {
  localStorage.setItem("preference:one", "first");
  localStorage.setItem("preference:two", "second");

  expect(defaultStorage.keys?.().sort()).toEqual(["preference:one", "preference:two"]);
});

it("degrades to empty values when localStorage methods throw", () => {
  vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
    throw new DOMException("blocked", "SecurityError");
  });
  vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new DOMException("blocked", "SecurityError");
  });
  vi.spyOn(Storage.prototype, "removeItem").mockImplementation(() => {
    throw new DOMException("blocked", "SecurityError");
  });
  vi.spyOn(Storage.prototype, "key").mockImplementation(() => {
    throw new DOMException("blocked", "SecurityError");
  });

  expect(defaultStorage.getItem("multica_token")).toBeNull();
  expect(() => defaultStorage.setItem("multica_token", "t")).not.toThrow();
  expect(() => defaultStorage.removeItem("multica_token")).not.toThrow();
  expect(defaultStorage.keys?.()).toEqual([]);
});

it("degrades when access to window.localStorage itself throws", () => {
  const original = Object.getOwnPropertyDescriptor(window, "localStorage");
  Object.defineProperty(window, "localStorage", {
    configurable: true,
    get() {
      throw new DOMException("blocked", "SecurityError");
    },
  });
  try {
    expect(defaultStorage.getItem("multica_token")).toBeNull();
    expect(() => defaultStorage.setItem("multica_token", "t")).not.toThrow();
    expect(() => defaultStorage.removeItem("multica_token")).not.toThrow();
    expect(defaultStorage.keys?.()).toEqual([]);
  } finally {
    if (original) Object.defineProperty(window, "localStorage", original);
  }
});
