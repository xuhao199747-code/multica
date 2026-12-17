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
