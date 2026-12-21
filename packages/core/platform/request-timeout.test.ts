import { afterEach, expect, it, vi } from "vitest";
import {
  RequestTimeoutError,
  STARTUP_REQUEST_TIMEOUT_MS,
  withRequestTimeout,
} from "./request-timeout";

afterEach(() => {
  vi.useRealTimers();
});

it("resolves with the request result before the timeout", async () => {
  await expect(
    withRequestTimeout(async () => "ok", { timeoutMs: 100, label: "test" }),
  ).resolves.toBe("ok");
});

it("rejects with RequestTimeoutError and aborts a pending request", async () => {
  vi.useFakeTimers();
  let signal: AbortSignal | undefined;
  const pending = withRequestTimeout(
    (incoming) => {
      signal = incoming;
      return new Promise<string>(() => {});
    },
    { timeoutMs: STARTUP_REQUEST_TIMEOUT_MS, label: "identity probe" },
  );
  const expectation = expect(pending).rejects.toBeInstanceOf(RequestTimeoutError);
  await vi.advanceTimersByTimeAsync(STARTUP_REQUEST_TIMEOUT_MS);
  await expectation;
  expect(signal?.aborted).toBe(true);
});
