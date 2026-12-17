/**
 * @vitest-environment jsdom
 */
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { chatRoomKeys } from "../chat/rooms";
import type { WSClient } from "../api/ws-client";
import { useRealtimeSync, type RealtimeSyncStores } from "./use-realtime-sync";

vi.mock("../platform/workspace-storage", () => ({
  getCurrentWsId: () => "ws-1",
  getCurrentSlug: () => "test-ws",
  createWorkspaceAwareStorage: (adapter: unknown) => adapter,
  registerForWorkspaceRehydration: () => {},
}));

vi.mock("../paths", () => ({
  useHasOnboarded: () => true,
  resolvePostAuthDestination: () => "/",
}));

type Handlers = Map<string, (payload: unknown) => void>;

function createMockWs(handlers: Handlers): WSClient {
  return {
    on: vi.fn((event: string, handler: (payload: unknown) => void) => {
      handlers.set(event, handler);
      return () => handlers.delete(event);
    }),
    onAny: vi.fn(() => () => {}),
    onReconnect: vi.fn(() => () => {}),
  } as unknown as WSClient;
}

function createStores(): RealtimeSyncStores {
  return {
    authStore: Object.assign(() => ({}), {
      getState: () => ({ user: { id: "u1" } }),
      subscribe: () => () => {},
      setState: () => {},
      destroy: () => {},
    }),
  } as unknown as RealtimeSyncStores;
}

describe("useRealtimeSync — group chat room events", () => {
  let qc: QueryClient;
  let handlers: Handlers;
  let invalidate: ReturnType<typeof vi.spyOn>;

  beforeEach(() => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    handlers = new Map();
    invalidate = vi.spyOn(qc, "invalidateQueries").mockResolvedValue();
    renderHook(() => useRealtimeSync(createMockWs(handlers), createStores()), {
      wrapper: function Wrapper({ children }: { children: ReactNode }) {
        return <QueryClientProvider client={qc}>{children}</QueryClientProvider>;
      },
    });
    invalidate.mockClear();
  });

  afterEach(() => {
    cleanup();
    qc.clear();
  });

  it.each(["chat_room:message", "chat_room:updated"])(
    "invalidates room detail, messages and memories on %s",
    (eventType) => {
      const handler = handlers.get(eventType);
      if (!handler) throw new Error(`${eventType} handler was not registered`);

      handler({ room_id: "room-1" });

      expect(invalidate).toHaveBeenCalledWith({ queryKey: chatRoomKeys.rooms("ws-1") });
      expect(invalidate).toHaveBeenCalledWith({ queryKey: chatRoomKeys.room("ws-1", "room-1") });
      expect(invalidate).toHaveBeenCalledWith({ queryKey: chatRoomKeys.messages("ws-1", "room-1") });
      expect(invalidate).toHaveBeenCalledWith({ queryKey: chatRoomKeys.memories("ws-1", "room-1") });
    },
  );
});
