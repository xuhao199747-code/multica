import { describe, expect, it, vi, beforeEach } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { I18nProvider } from "@multica/core/i18n/react";
import type { ChatRoom } from "@multica/core/types";
import { NavigationProvider, type NavigationAdapter } from "../../navigation";
import enChat from "../../locales/en/chat.json";
import enCommon from "../../locales/en/common.json";
import enLayout from "../../locales/en/layout.json";

const copyTextMock = vi.hoisted(() => vi.fn(async () => true));
const roomMutations = vi.hoisted(() => ({
  update: vi.fn(),
  remove: vi.fn(),
  pin: vi.fn(),
  archive: vi.fn(),
  stopAll: vi.fn(),
}));

vi.mock("@multica/ui/lib/clipboard", () => ({ copyText: copyTextMock }));
vi.mock("../../common/actor-avatar", () => ({
  ActorAvatar: ({ actorId }: { actorId: string }) => <span data-testid={`avatar-${actorId}`} />,
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
vi.mock("@multica/core/paths", () => ({
  paths: { workspace: (slug: string) => ({ chat: () => `/${slug}/chat` }) },
  useWorkspaceSlug: () => "acme",
}));
vi.mock("@multica/core/chat/rooms", () => ({
  useUpdateChatRoom: () => ({ mutateAsync: roomMutations.update, isPending: false }),
  useDeleteChatRoom: () => ({ mutateAsync: roomMutations.remove, isPending: false }),
  useSetChatRoomPinned: () => ({ mutate: roomMutations.pin, isPending: false }),
  useSetChatRoomArchived: () => ({ mutate: roomMutations.archive, isPending: false }),
  useStopAllChatRoomTasks: () => ({ mutateAsync: roomMutations.stopAll, isPending: false }),
}));
vi.mock("../../common/row-actions-menu", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../common/row-actions-menu")>();
  return actual;
});

import { ChatRoomListRow } from "./chat-room-list-row";

const TEST_RESOURCES = { en: { chat: enChat, common: enCommon, layout: enLayout } };
const room: ChatRoom = {
  id: "room-1",
  workspace_id: "ws-1",
  squad_id: "squad-1",
  project_id: null,
  creator_id: "user-1",
  lead_agent_id: "agent-1",
  title: "产品群聊",
  instructions: "",
  status: "active",
  pinned: false,
  next_sequence: 1,
  last_read_sequence: 1,
  unread_count: 0,
  pending_approvals: 0,
  active_tasks: 0,
  members: [],
  created_at: "2026-12-16T10:00:00Z",
  updated_at: "2026-12-16T10:00:00Z",
};

beforeEach(() => {
  vi.clearAllMocks();
  copyTextMock.mockResolvedValue(true);
});

function renderListRow(overrides: Partial<ChatRoom> = {}) {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <I18nProvider locale="en" resources={TEST_RESOURCES}>
        <ChatRoomListRow room={{ ...room, ...overrides }} active={false} onSelect={vi.fn()} />
      </I18nProvider>
    </QueryClientProvider>,
  );
}

describe("ChatRoomListRow status preview", () => {
  it("shows a spinner and assigning copy while a hidden route task is in flight", () => {
    renderListRow({
      routing: true,
      active_tasks: 0,
      unread_count: 2,
      pending_approvals: 1,
      last_message: {
        content: "帮我看看这个方案",
        sender_type: "member",
        created_at: "2026-12-16T10:00:00Z",
      },
    });
    const assigning = screen.getByText(enChat.room.list.assigning);
    const status = document.querySelector('[data-room-list-routing="true"]');
    expect(status).not.toBeNull();
    expect(status).toContainElement(assigning);
    expect(status?.querySelector('[data-slot="spinner"]')).not.toBeNull();
    expect(screen.queryByText(/帮我看看这个方案/)).not.toBeInTheDocument();
    // The old green dot is gone; unread and approval badges stay.
    expect(screen.queryByRole("img", { name: enChat.room.list.running })).not.toBeInTheDocument();
    expect(screen.getByLabelText("2 unread messages")).toBeInTheDocument();
    expect(screen.getByLabelText("1 pending approval")).toBeInTheDocument();
  });

  it("shows a green spinner and typing copy while visible tasks are active", () => {
    renderListRow({
      routing: false,
      active_tasks: 1,
      last_message: {
        content: "帮我看看这个方案",
        sender_type: "member",
        created_at: "2026-12-16T10:00:00Z",
      },
    });
    const typing = screen.getByText(enChat.list.typing);
    const status = document.querySelector('[data-room-list-typing="true"]');
    expect(status).not.toBeNull();
    expect(status).toContainElement(typing);
    expect(status).toHaveClass("text-success");
    expect(status?.querySelector('[data-slot="spinner"]')).not.toBeNull();
    expect(screen.queryByText(/帮我看看这个方案/)).not.toBeInTheDocument();
    expect(screen.queryByRole("img", { name: enChat.room.list.running })).not.toBeInTheDocument();
  });

  it("keeps the last-message preview for an idle room", () => {
    renderListRow({
      routing: false,
      active_tasks: 0,
      last_message: {
        content: "最后一条消息",
        sender_type: "member",
        created_at: "2026-12-16T10:00:00Z",
      },
    });
    expect(screen.getByText(/最后一条消息/)).toBeInTheDocument();
    expect(screen.queryByText(enChat.room.list.assigning)).not.toBeInTheDocument();
    expect(screen.queryByText(enChat.list.typing)).not.toBeInTheDocument();
    expect(document.querySelector('[data-room-list-routing="true"]')).toBeNull();
    expect(document.querySelector('[data-room-list-typing="true"]')).toBeNull();
  });
});

describe("ChatRoomListRow copy link", () => {
  it("copies a shareable ?room= URL from the row menu", async () => {
    const navigation: NavigationAdapter = {
      push: vi.fn(),
      replace: vi.fn(),
      back: vi.fn(),
      pathname: "/acme/chat",
      searchParams: new URLSearchParams(),
      hash: "",
      getShareableUrl: (path) => `https://multica.example${path}`,
    };
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <I18nProvider locale="en" resources={TEST_RESOURCES}>
          <NavigationProvider value={navigation}>
            <ChatRoomListRow room={room} active={false} onSelect={vi.fn()} />
          </NavigationProvider>
        </I18nProvider>
      </QueryClientProvider>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Group chat actions" }));
    fireEvent.click(screen.getByRole("menuitem", { name: enLayout.rail.copy_link }));
    await waitFor(() =>
      expect(copyTextMock).toHaveBeenCalledWith("https://multica.example/acme/chat?room=room-1"),
    );
  });
});
