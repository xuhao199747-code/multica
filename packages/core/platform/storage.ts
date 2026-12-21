import type { StorageAdapter } from "../types/storage";

// Third-party storage access inside an embedded cross-site iframe can throw
// SecurityError / QuotaExceededError (Safari ITP, locked-down WebViews). Every
// method has to degrade to an empty/failed read instead of throwing during
// module evaluation or React render — a throw there crashes the whole client
// bundle before it can mount the login page.
function getLocalStorage(): Storage | null {
  if (typeof window === "undefined") return null;
  try {
    return window.localStorage;
  } catch {
    return null;
  }
}

/** SSR-safe localStorage wrapper that also tolerates blocked storage. */
export const defaultStorage: StorageAdapter = {
  getItem: (k) => {
    try {
      return getLocalStorage()?.getItem(k) ?? null;
    } catch {
      return null;
    }
  },
  setItem: (k, v) => {
    try {
      getLocalStorage()?.setItem(k, v);
    } catch {
      // Storage blocked or full — keep the in-memory session usable.
    }
  },
  removeItem: (k) => {
    try {
      getLocalStorage()?.removeItem(k);
    } catch {
      // Storage blocked — nothing to remove.
    }
  },
  keys: () => {
    try {
      const storage = getLocalStorage();
      if (!storage) return [];
      return Array.from({ length: storage.length }, (_, index) => storage.key(index))
        .filter((key): key is string => key !== null);
    } catch {
      return [];
    }
  },
};
