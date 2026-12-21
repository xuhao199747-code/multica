/**
 * Bounded startup requests. A fetch inside a restricted cross-site iframe can
 * hang forever without rejecting (neither resolved nor network-errored), and a
 * startup path that awaits it would never reach the login screen. A timeout
 * aborts the request when possible and rejects with a recognizable error.
 */
export const STARTUP_REQUEST_TIMEOUT_MS = 5_000;

export class RequestTimeoutError extends Error {
  readonly label: string;
  readonly timeoutMs: number;

  constructor(label: string, timeoutMs: number) {
    super(`${label} timed out after ${timeoutMs}ms`);
    this.name = "RequestTimeoutError";
    this.label = label;
    this.timeoutMs = timeoutMs;
  }
}

export function withRequestTimeout<T>(
  run: (signal: AbortSignal | undefined) => Promise<T>,
  options: { timeoutMs?: number; label?: string } = {},
): Promise<T> {
  const timeoutMs = options.timeoutMs ?? STARTUP_REQUEST_TIMEOUT_MS;
  const label = options.label ?? "request";
  const controller =
    typeof AbortController !== "undefined" ? new AbortController() : null;
  let timer: ReturnType<typeof setTimeout> | undefined;

  const timeout = new Promise<never>((_, reject) => {
    timer = setTimeout(() => {
      controller?.abort();
      reject(new RequestTimeoutError(label, timeoutMs));
    }, timeoutMs);
  });

  let work: Promise<T>;
  try {
    work = run(controller?.signal);
  } catch (err) {
    work = Promise.reject(err);
  }

  return Promise.race([work, timeout]).finally(() => {
    if (timer !== undefined) clearTimeout(timer);
  });
}
