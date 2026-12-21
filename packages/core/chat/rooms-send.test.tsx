// @vitest-environment jsdom
import { cleanup, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "../api";
import type { ChatRoom, ChatRoomMessage } from "../types";
import { chatRoomKeys, useSendChatRoomMessage } from "./rooms";

vi.mock("../api", () => ({ api: { sendChatRoomMessage: vi.fn() } }));
vi.mock("../hooks", () => ({ useWorkspaceId: () => "ws-1" }));

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

const roomId = "room-1";
const NOW = "2026-12-21T00:00:00Z";
const existing: ChatRoomMessage = {
  id: "m1",
  room_id: roomId,
  sequence: 1,
  sender_type: "agent",
  sender_id: "agent-1",
  content: "之前的回复",
  message_kind: "message",
  created_at: NOW,
};
const sent: ChatRoomMessage = {
  id: "m2",
  room_id: roomId,
  sequence: 2,
  sender_type: "member",
  sender_id: "user-1",
  content: "刚发出去的消息",
  message_kind: "message",
  created_at: NOW,
};

function setup() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(chatRoomKeys.messages("ws-1", roomId), {
    messages: [existing],
    next_sequence: 2,
    has_more: false,
  });
  const room = {
    id: roomId,
    workspace_id: "ws-1",
    creator_id: "user-1",
    lead_agent_id: "agent-1",
    title: "产品小队",
    instructions: "",
    status: "active",
    pinned: false,
    next_sequence: 2,
    last_read_sequence: 1,
    unread_count: 0,
    pending_approvals: 0,
    active_tasks: 0,
    last_message: { content: existing.content, sender_type: "agent", created_at: NOW },
    created_at: NOW,
    updated_at: NOW,
  } satisfies ChatRoom;
  client.setQueryData<ChatRoom[]>(chatRoomKeys.rooms("ws-1"), [room]);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  return { client, wrapper };
}

describe("useSendChatRoomMessage immediate cache patch", () => {
  it("shows the accepted message immediately without waiting for a refetch", async () => {
    vi.mocked(api.sendChatRoomMessage).mockResolvedValue({ message: sent, tasks: [], routing: false });
    const { client, wrapper } = setup();
    const { result } = renderHook(() => useSendChatRoomMessage(roomId), { wrapper });

    const response = await result.current.mutateAsync("刚发出去的消息");
    expect(response.message.id).toBe("m2");
    await waitFor(() => {
      const data = client.getQueryData<{ messages: ChatRoomMessage[]; next_sequence: number }>(
        chatRoomKeys.messages("ws-1", roomId),
      );
      expect(data?.messages.map((m) => m.id)).toEqual(["m1", "m2"]);
      expect(data?.next_sequence).toBe(2);
    });
    const rooms = client.getQueryData<ChatRoom[]>(chatRoomKeys.rooms("ws-1"));
    expect(rooms?.[0]?.last_message?.content).toBe("刚发出去的消息");
    expect(rooms?.[0]?.routing).toBeUndefined();
  });

  it("does not duplicate an already-present returned message", async () => {
    vi.mocked(api.sendChatRoomMessage).mockResolvedValue({ message: sent, tasks: [], routing: false });
    const { client, wrapper } = setup();
    const { result } = renderHook(() => useSendChatRoomMessage(roomId), { wrapper });

    await result.current.mutateAsync("刚发出去的消息");
    await result.current.mutateAsync("刚发出去的消息");
    const data = client.getQueryData<{ messages: ChatRoomMessage[] }>(
      chatRoomKeys.messages("ws-1", roomId),
    );
    expect(data?.messages.filter((m) => m.id === "m2")).toHaveLength(1);
  });

  it("still mirrors an explicit routing=true response into the cache", async () => {
    vi.mocked(api.sendChatRoomMessage).mockResolvedValue({ message: sent, tasks: [], routing: true });
    const { client, wrapper } = setup();
    const { result } = renderHook(() => useSendChatRoomMessage(roomId), { wrapper });

    await result.current.mutateAsync("刚发出去的消息");
    const rooms = client.getQueryData<ChatRoom[]>(chatRoomKeys.rooms("ws-1"));
    expect(rooms?.[0]?.routing).toBe(true);
  });
});
