import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { I18nProvider } from "@multica/core/i18n/react";
import zhChat from "../../locales/zh-Hans/chat.json";

const TEST_RESOURCES = { "zh-Hans": { chat: zhChat } };

const state = vi.hoisted(() => ({
  squads: [] as { id: string; name: string; archived_at?: string | null }[],
  projects: [] as { id: string; title: string }[],
  squadError: null as Error | null,
}));
const createRoom = vi.hoisted(() => vi.fn());

vi.mock("@multica/core/hooks", () => ({
  useWorkspaceId: () => "ws-1",
}));
vi.mock("@multica/core/workspace/queries", () => ({
  squadListOptions: () => ({
    queryKey: ["squads"],
    queryFn: async () => {
      if (state.squadError) throw state.squadError;
      return state.squads;
    },
  }),
}));
vi.mock("@multica/core/projects/queries", () => ({
  projectListOptions: () => ({
    queryKey: ["projects"],
    queryFn: async () => state.projects,
  }),
}));
vi.mock("@multica/core/chat/rooms", () => ({
  useCreateChatRoom: () => ({ mutateAsync: createRoom, isPending: false }),
}));

import { ChatRoomCreateDialog } from "./chat-room-create-dialog";

function renderDialog(props: Partial<React.ComponentProps<typeof ChatRoomCreateDialog>> = {}) {
  const onClose = props.onClose ?? vi.fn();
  const onCreated = props.onCreated ?? vi.fn();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const utils = render(
    <QueryClientProvider client={client}>
      <I18nProvider locale="zh-Hans" resources={TEST_RESOURCES}>
        <ChatRoomCreateDialog open onClose={onClose} onCreated={onCreated} {...props} />
      </I18nProvider>
    </QueryClientProvider>,
  );
  return { ...utils, onClose, onCreated };
}

beforeEach(() => {
  vi.clearAllMocks();
  state.squads = [
    { id: "squad-1", name: "产品小队" },
    { id: "squad-old", name: "旧小队", archived_at: "2026-01-01T00:00:00Z" },
  ];
  state.projects = [{ id: "project-1", title: "企业官网" }];
  state.squadError = null;
  createRoom.mockResolvedValue({ id: "room-new" });
});

describe("ChatRoomCreateDialog", () => {
  it("creates a room from a squad, title and optional project", async () => {
    const { onClose, onCreated } = renderDialog();
    const squadSelect = screen.getByLabelText("选择小队") as HTMLSelectElement;
    await waitFor(() => expect(squadSelect.options.length).toBe(2));
    expect(Array.from(squadSelect.options).map((o) => o.text)).not.toContain("旧小队");

    fireEvent.change(squadSelect, { target: { value: "squad-1" } });
    fireEvent.change(screen.getByLabelText("群聊名称"), { target: { value: "  产品讨论  " } });
    fireEvent.change(screen.getByLabelText("选择项目"), { target: { value: "project-1" } });
    fireEvent.click(screen.getByRole("button", { name: "创建群聊" }));

    await waitFor(() =>
      expect(createRoom).toHaveBeenCalledWith({
        squad_id: "squad-1",
        title: "产品讨论",
        project_id: "project-1",
      }),
    );
    await waitFor(() => expect(onCreated).toHaveBeenCalledWith("room-new"));
    expect(onClose).toHaveBeenCalled();
  });

  it("locks the project selector and submits the current project when opened from a project", async () => {
    const { onClose, onCreated } = renderDialog({ lockedProjectId: "project-1" });
    const squadSelect = screen.getByLabelText("选择小队") as HTMLSelectElement;
    await waitFor(() => expect(squadSelect.options.length).toBe(2));
    const projectSelect = screen.getByLabelText("选择项目") as HTMLSelectElement;
    expect(projectSelect.value).toBe("project-1");
    expect(projectSelect.disabled).toBe(true);
    expect(screen.getByText(/已关联当前项目/)).toBeInTheDocument();

    fireEvent.change(squadSelect, { target: { value: "squad-1" } });
    fireEvent.change(screen.getByLabelText("群聊名称"), { target: { value: "项目讨论" } });
    fireEvent.click(screen.getByRole("button", { name: "创建群聊" }));

    await waitFor(() =>
      expect(createRoom).toHaveBeenCalledWith({
        squad_id: "squad-1",
        title: "项目讨论",
        project_id: "project-1",
      }),
    );
    await waitFor(() => expect(onCreated).toHaveBeenCalledWith("room-new"));
    expect(onClose).toHaveBeenCalled();
  });

  it("requires a squad before submitting", async () => {
    renderDialog();
    await screen.findByRole("option", { name: "产品小队" });
    fireEvent.click(screen.getByRole("button", { name: "创建群聊" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("请选择一个小队");
    expect(createRoom).not.toHaveBeenCalled();
  });

  it("surfaces create failures and keeps the dialog open", async () => {
    createRoom.mockRejectedValueOnce(new Error("failed to snapshot squad"));
    const { onClose, onCreated } = renderDialog();
    const squadSelect = screen.getByLabelText("选择小队");
    await screen.findByRole("option", { name: "产品小队" });
    fireEvent.change(squadSelect, { target: { value: "squad-1" } });
    fireEvent.click(screen.getByRole("button", { name: "创建群聊" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("failed to snapshot squad");
    expect(onCreated).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("closes on Escape and on backdrop click", async () => {
    const { onClose } = renderDialog();
    await screen.findByRole("option", { name: "产品小队" });
    fireEvent.keyDown(document.activeElement ?? document, { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);

    const overlay = document.querySelector('[data-slot="dialog-overlay"]')!;
    fireEvent.pointerDown(overlay, { pointerType: "mouse", button: 0 });
    fireEvent.mouseDown(overlay);
    fireEvent.click(overlay);
    expect(onClose).toHaveBeenCalledTimes(2);
  });

  it("explains when there is no active squad to bind", async () => {
    state.squads = [];
    renderDialog();
    expect(await screen.findByText(/暂无可用小队/)).toBeInTheDocument();
  });
});
