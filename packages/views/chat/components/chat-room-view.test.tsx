import { cloneElement, forwardRef, useEffect, useImperativeHandle, useRef } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { I18nProvider } from "@multica/core/i18n/react";
import { ApiError, setApiInstance, type ApiClient } from "@multica/core/api";
import { createChatStore, registerChatStore, useChatStore } from "@multica/core/chat";
import { chatKeys } from "@multica/core/chat/queries";
import type {
  Agent,
  ChatRoom,
  ChatRoomMessage,
  ChatRoomRoutine,
  Project,
  TaskMessagePayload,
} from "@multica/core/types";
import zhChat from "../../locales/zh-Hans/chat.json";
import zhCommon from "../../locales/zh-Hans/common.json";
import zhEditor from "../../locales/zh-Hans/editor.json";
import zhIssues from "../../locales/zh-Hans/issues.json";

const TEST_RESOURCES = {
  "zh-Hans": { chat: zhChat, common: zhCommon, editor: zhEditor, issues: zhIssues },
};
const draftMemory = new Map<string, string>();
registerChatStore(
  createChatStore({
    storage: {
      getItem: (k) => draftMemory.get(k) ?? null,
      setItem: (k, v) => void draftMemory.set(k, v),
      removeItem: (k) => void draftMemory.delete(k),
    },
  }),
);
const squad = {
  id: "squad-1",
  workspace_id: "ws-1",
  name: "产品小队",
  description: "",
  instructions: "",
  avatar_url: "https://example.com/squad-avatar.png",
  leader_id: "agent-lead",
  creator_id: "user-1",
  created_at: "2026-12-16T10:00:00Z",
  updated_at: "2026-12-16T10:00:00Z",
  archived_at: null,
  archived_by: null,
};

const toastError = vi.hoisted(() => vi.fn());
const toastSuccess = vi.hoisted(() => vi.fn());
const markRead = vi.hoisted(() => vi.fn());
const copyTextMock = vi.hoisted(() => vi.fn(async () => true));
const uploadFileMock = vi.hoisted(() => vi.fn());
const listOlderMessagesMock = vi.hoisted(() => vi.fn());
const searchMessagesMock = vi.hoisted(() => vi.fn());
const listRoutinesMock = vi.hoisted(() => vi.fn());
const listRoutineRunsMock = vi.hoisted(() => vi.fn());
const state = vi.hoisted(() => ({
  room: null as ChatRoom | null,
  messages: [] as ChatRoomMessage[],
  hasMore: false,
  memories: [] as { id: string; room_id: string; text: string; origin: string; protected: boolean; layer: string; version: number; created_at: string; updated_at: string }[],
  limit: 32,
  maxChars: 500,
  nextSequence: 10,
  routines: [] as ChatRoomRoutine[],
  wakeups: [] as import("@multica/core/types").ChatWakeup[],
}));

const listTaskMessages = vi.hoisted(() => vi.fn(async () => [] as TaskMessagePayload[]));
const editorProps = vi.hoisted(() => ({
  last: null as null | Record<string, unknown>,
}));

const mocks = vi.hoisted(() => ({
  send: vi.fn(),
  updateRoom: vi.fn(),
  deleteRoom: vi.fn(),
  addMember: vi.fn(),
  removeMember: vi.fn(),
  syncMembers: vi.fn(),
  continueSession: vi.fn(),
  createMemory: vi.fn(),
  updateMemory: vi.fn(),
  removeMemory: vi.fn(),
  clearMemories: vi.fn(),
  stop: vi.fn(),
  stopAll: vi.fn(),
  reassign: vi.fn(),
  approve: vi.fn(),
  reject: vi.fn(),
  createRoutine: vi.fn(),
  updateRoutine: vi.fn(),
  pauseRoutine: vi.fn(),
  resumeRoutine: vi.fn(),
  removeRoutine: vi.fn(),
}));

function mutation(fn: ReturnType<typeof vi.fn>) {
  return { mutateAsync: fn, isPending: false };
}

vi.mock("sonner", () => ({
  toast: { error: toastError, success: toastSuccess },
}));

vi.mock("@multica/ui/lib/clipboard", () => ({
  copyText: copyTextMock,
}));

vi.mock("../../common/actor-avatar", () => ({
  ActorAvatar: ({
    actorType,
    actorId,
    name,
    avatarUrl,
  }: {
    actorType: string;
    actorId: string;
    name?: string;
    avatarUrl?: string | null;
  }) => (
    <span
      data-testid={`avatar-${actorType}-${actorId}`}
      data-avatar-url={avatarUrl ?? ""}
      data-name={name ?? ""}
    />
  ),
}));

vi.mock("@multica/core/chat/mutations", () => ({
  useCancelChatWakeup: () => ({ mutate: vi.fn(), isPending: false }),
  useRescheduleChatWakeup: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useRetryChatWakeup: () => ({ mutate: vi.fn(), isPending: false }),
}));

vi.mock("@multica/core/chat/rooms", () => ({
  chatRoomKeys: {
    room: () => ["test-room"],
  },
  chatRoomDetailOptions: () => ({ queryKey: ["test-room"], queryFn: async () => state.room }),
  chatRoomMessagesOptions: () => ({
    queryKey: ["test-messages"],
    queryFn: async () => ({
      messages: state.messages,
      next_sequence: state.nextSequence,
      has_more: state.hasMore,
    }),
  }),
  chatRoomRoutinesOptions: () => ({
    queryKey: ["test-routines"],
    queryFn: async () => ({
      routines: state.routines,
      min_interval_seconds: 180,
      default_timezone: "UTC",
    }),
  }),
  chatRoomWakeupsOptions: () => ({
    queryKey: ["test-room-wakeups"],
    queryFn: async () => state.wakeups,
    initialData: state.wakeups,
    staleTime: Infinity,
  }),
  chatRoomMemoriesOptions: () => ({
    queryKey: ["test-memories"],
    queryFn: async () => ({
      memories: state.memories,
      limit: state.limit,
      max_chars: state.maxChars,
      essential_budget_bytes: 8000,
      essential_used_bytes: 42,
      essential_count: state.memories.filter((m) => m.layer !== "searchable").length,
      searchable_count: state.memories.filter((m) => m.layer === "searchable").length,
      searchable_max_items: 3,
      searchable_max_bytes: 2000,
    }),
  }),
  useSendChatRoomMessage: () => mutation(mocks.send),
  useUpdateChatRoom: () => mutation(mocks.updateRoom),
  useDeleteChatRoom: () => mutation(mocks.deleteRoom),
  useChatRoomMemberMutations: () => ({
    add: mutation(mocks.addMember),
    remove: mutation(mocks.removeMember),
    sync: mutation(mocks.syncMembers),
    continueSession: mutation(mocks.continueSession),
  }),
  useChatRoomMemoryMutations: () => ({
    create: mutation(mocks.createMemory),
    update: mutation(mocks.updateMemory),
    remove: mutation(mocks.removeMemory),
    clear: mutation(mocks.clearMemories),
  }),
  useChatRoomTaskControls: () => ({
    stop: mutation(mocks.stop),
    stopAll: mutation(mocks.stopAll),
    reassign: mutation(mocks.reassign),
    approve: mutation(mocks.approve),
    reject: mutation(mocks.reject),
  }),
  useChatRoomRoutineMutations: () => ({
    create: mutation(mocks.createRoutine),
    update: mutation(mocks.updateRoutine),
    pause: mutation(mocks.pauseRoutine),
    resume: mutation(mocks.resumeRoutine),
    remove: mutation(mocks.removeRoutine),
  }),
  useMarkChatRoomRead: () => ({ mutate: markRead }),
}));

vi.mock("../../editor", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../editor")>()),
  useFileDropZone: () => ({ isDragOver: false, dropZoneProps: {} }),
  FileDropOverlay: () => null,
  ContentEditor: forwardRef(function MockContentEditor(
    props: {
      value?: string;
      onUpdate?: (md: string) => void;
      onSubmit?: () => void;
      onAttachFiles?: (files: File[]) => void;
      ariaLabel?: string;
      placeholder?: string;
      enableSlashCommands?: boolean;
      mentionMode?: string;
      mentionRoomItems?: unknown[];
    },
    ref: React.Ref<unknown>,
  ) {
    const { value, onUpdate, onSubmit, onAttachFiles, ariaLabel, placeholder } = props;
    editorProps.last = props as unknown as Record<string, unknown>;
    const valueRef = useRef(value ?? "");
    useEffect(() => {
      if (value !== undefined) valueRef.current = value;
    }, [value]);
    useImperativeHandle(ref, () => ({
      getMarkdown: () => valueRef.current,
      clearContent: () => {
        valueRef.current = "";
      },
      blur: () => {},
      focus: () => {},
      uploadFile: async (file: File) => {
        onAttachFiles?.([file]);
        return null;
      },
      hasActiveUploads: () => false,
      insertUploadPlaceholder: () => true,
      settleUploadPlaceholder: () => false,
      insertMarkdownAtEnd: () => true,
      flushPendingUpdate: () => null,
      adoptContent: (markdown: string) => {
        valueRef.current = markdown;
      },
    }));
    return (
      <textarea
        aria-label={ariaLabel}
        placeholder={placeholder}
        value={value ?? ""}
        onChange={(event) => {
          valueRef.current = event.target.value;
          onUpdate?.(event.target.value);
        }}
        onKeyDown={(event) => {
          if (event.key === "Enter" && !event.shiftKey && !event.nativeEvent.isComposing) {
            event.preventDefault();
            onSubmit?.();
          }
        }}
        onPaste={(event) => {
          const files = Array.from(event.clipboardData?.files ?? []);
          if (files.length === 0) return;
          event.preventDefault();
          onAttachFiles?.(files);
        }}
      />
    );
  }),
}));

vi.mock("../../projects/components/project-picker", () => ({
  ProjectPicker: ({
    projectId,
    onUpdate,
    triggerRender,
    disabled,
  }: {
    projectId: string;
    onUpdate: (updates: { project_id: string | null }) => void;
    triggerRender: React.ReactElement<{
      onClick?: () => void;
      children?: React.ReactNode;
      "data-project-picker-disabled"?: string;
    }>;
    disabled?: boolean;
  }) =>
    cloneElement(triggerRender, {
      onClick: () => onUpdate({ project_id: "project-2" }),
      children: projectId,
      "data-project-picker-disabled": disabled ? "true" : "false",
    }),
}));

import { ChatRoomView } from "./chat-room-view";

const NOW = "2026-12-16T10:00:00Z";

function makeRoom(overrides: Partial<ChatRoom> = {}): ChatRoom {
  return {
    id: "room-1",
    workspace_id: "ws-1",
    squad_id: "squad-1",
    project_id: null,
    creator_id: "user-1",
    lead_agent_id: "agent-lead",
    title: "产品小队",
    instructions: "",
    status: "active",
    pinned: false,
    next_sequence: 10,
    last_read_sequence: 10,
    unread_count: 0,
    pending_approvals: 0,
    active_tasks: 0,
    members: [
      { agent_id: "agent-lead", name: "队长甲", role: "leader" },
      { agent_id: "agent-2", name: "成员乙", role: "member" },
    ],
    approvals: [],
    tasks: [],
    created_at: NOW,
    updated_at: NOW,
    ...overrides,
  };
}

const agents = [
  { id: "agent-lead", name: "队长甲" },
  { id: "agent-2", name: "成员乙" },
  { id: "agent-3", name: "成员丙" },
] as unknown as Agent[];

const projects = [{ id: "project-1", title: "企业官网" }] as unknown as Project[];

function renderRoom(
  props: Partial<React.ComponentProps<typeof ChatRoomView>> = {},
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
) {
  return render(
    <QueryClientProvider client={client}>
      <I18nProvider locale="zh-Hans" resources={TEST_RESOURCES}>
        <ChatRoomView
          wsId="ws-1"
          roomId="room-1"
          agents={agents}
          projects={projects}
          squads={[squad as unknown as import("@multica/core/types").Squad]}
          {...props}
        />
      </I18nProvider>
    </QueryClientProvider>,
  );
}

function openRoomMenu() {
  fireEvent.click(screen.getByRole("button", { name: "更多操作" }));
}

function clickMenuItem(name: string) {
  fireEvent.click(screen.getByRole("menuitem", { name }));
}

function makeMessages(count: number, roomId = "room-1"): ChatRoomMessage[] {
  return Array.from({ length: count }, (_, index) => ({
    id: `m${index + 1}`,
    room_id: roomId,
    sequence: index + 1,
    sender_type: index % 2 === 0 ? "agent" : "member",
    sender_id: index % 2 === 0 ? "agent-lead" : "user-1",
    content: `消息 ${index + 1}`,
    message_kind: "message",
    created_at: NOW,
  }));
}

interface ScrollMetrics {
  scrollHeight: number;
  clientHeight: number;
  scrollTop: number;
}

function installScrollMetrics(el: HTMLElement, metrics: ScrollMetrics) {
  Object.defineProperty(el, "scrollHeight", {
    configurable: true,
    get: () => metrics.scrollHeight,
  });
  Object.defineProperty(el, "clientHeight", {
    configurable: true,
    get: () => metrics.clientHeight,
  });
  Object.defineProperty(el, "scrollTop", {
    configurable: true,
    get: () => metrics.scrollTop,
    set: (value: number) => {
      metrics.scrollTop = Math.max(
        0,
        Math.min(value, Math.max(0, metrics.scrollHeight - metrics.clientHeight)),
      );
    },
  });
}

function stubFrames() {
  const frames = new Map<number, FrameRequestCallback>();
  let nextId = 1;
  vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
    const id = nextId++;
    frames.set(id, cb);
    return id;
  });
  vi.stubGlobal("cancelAnimationFrame", (id: number) => {
    frames.delete(id);
  });
  return {
    flush() {
      let guard = 0;
      while (frames.size > 0 && guard < 100) {
        const [id, cb] = frames.entries().next().value!;
        frames.delete(id);
        cb(0);
        guard += 1;
      }
    },
  };
}

function stubResizeObserver() {
  const callbacks = new Set<ResizeObserverCallback>();
  class TestResizeObserver {
    private callback: ResizeObserverCallback;
    constructor(callback: ResizeObserverCallback) {
      this.callback = callback;
      callbacks.add(callback);
    }
    observe() {}
    unobserve() {}
    disconnect() {
      callbacks.delete(this.callback);
    }
  }
  vi.stubGlobal("ResizeObserver", TestResizeObserver);
  return {
    fire() {
      for (const callback of Array.from(callbacks)) {
        callback([], {} as ResizeObserver);
      }
    },
  };
}

beforeEach(() => {
  vi.clearAllMocks();
  draftMemory.clear();
  useChatStore.getState().clearInputDraft("room:room-1");
  state.room = makeRoom();
  state.messages = [];
  state.hasMore = false;
  state.memories = [];
  state.limit = 32;
  state.maxChars = 500;
  state.nextSequence = 10;
  state.routines = [];
  state.wakeups = [];
  copyTextMock.mockResolvedValue(true);
  uploadFileMock.mockResolvedValue({
    id: "att-1",
    filename: "photo.png",
    content_type: "image/png",
    size_bytes: 4,
    url: "https://cdn.example.com/photo.png",
    download_url: "/api/attachments/att-1/download",
    markdown_url: "/api/attachments/att-1/download",
  });
  listOlderMessagesMock.mockResolvedValue({ messages: [], next_sequence: 10, has_more: false });
  searchMessagesMock.mockResolvedValue({ results: [], has_more: false });
  listRoutinesMock.mockResolvedValue({ routines: [], min_interval_seconds: 180, default_timezone: "UTC" });
  listRoutineRunsMock.mockResolvedValue([]);
  listTaskMessages.mockResolvedValue([]);
  setApiInstance({
    listTaskMessages,
    uploadFile: uploadFileMock,
    listChatRoomMessages: listOlderMessagesMock,
    searchChatRoomMessages: searchMessagesMock,
    listChatRoomRoutines: listRoutinesMock,
    listChatRoomRoutineRuns: listRoutineRunsMock,
  } as unknown as ApiClient);
  for (const fn of Object.values(mocks)) fn.mockResolvedValue(undefined);
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("ChatRoomView", () => {
  it("renders the room header, agent identities, approval card and task strip", async () => {
    state.room = makeRoom({
      active_tasks: 2,
      pending_approvals: 1,
      project_id: "project-1",
      approvals: [
        {
          id: "approval-1",
          room_id: "room-1",
          kind: "dispatch_limit",
          status: "pending",
          summary: "派发次数已达上限，是否继续？",
          created_at: NOW,
        },
      ],
      tasks: [
        {
          id: "task-1",
          room_id: "room-1",
          root_task_id: "task-1",
          owner_agent_id: "agent-2",
          kind: "root",
          state: "running",
          instruction: "整理需求",
          requested_by_type: "member",
          assignment_count: 0,
          reply_count: 0,
          created_at: NOW,
          updated_at: NOW,
        },
        {
          id: "task-2",
          room_id: "room-1",
          root_task_id: "task-2",
          owner_agent_id: "agent-lead",
          kind: "root",
          state: "paused",
          instruction: "等待确认",
          requested_by_type: "member",
          assignment_count: 0,
          reply_count: 0,
          created_at: NOW,
          updated_at: NOW,
        },
      ],
    });
    state.messages = [
      {
        id: "m1",
        room_id: "room-1",
        sequence: 1,
        sender_type: "member",
        sender_id: "user-1",
        content: "帮我看看这个需求",
        message_kind: "message",
        created_at: NOW,
      },
      {
        id: "m2",
        room_id: "room-1",
        sequence: 2,
        sender_type: "agent",
        sender_id: "agent-lead",
        content: "我来安排",
        message_kind: "message",
        created_at: NOW,
      },
      {
        id: "m3",
        room_id: "room-1",
        sequence: 3,
        sender_type: "agent",
        sender_id: "agent-lead",
        content: "派给 @成员乙：整理需求",
        message_kind: "assignment",
        created_at: NOW,
      },
      {
        id: "m4",
        room_id: "room-1",
        sequence: 4,
        sender_type: "system",
        content: "派发次数已达上限，是否继续？",
        message_kind: "approval",
        metadata: { approval_id: "approval-1" },
        created_at: NOW,
      },
    ];

    renderRoom();

    expect(await screen.findByText("产品小队")).toBeInTheDocument();
    // Header uses the shared squad avatar image instead of a generic icon.
    const headerAvatar = screen.getAllByTestId("avatar-squad-squad-1")[0]!;
    expect(headerAvatar).toHaveAttribute(
      "data-avatar-url",
      "https://example.com/squad-avatar.png",
    );
    const headerBadge = within(headerAvatar.parentElement!).getByRole("img", {
      name: "群聊",
    });
    expect(headerBadge).toHaveAttribute("data-chat-room-badge");
    expect(screen.queryByText(/项目：企业官网/)).not.toBeInTheDocument();
    expect(screen.getByText("你")).toBeInTheDocument();
    expect(screen.getAllByText("队长甲").length).toBeGreaterThan(0);
    expect(screen.getAllByText("队长").length).toBeGreaterThan(0);
    // Task metadata labels are not part of the chat surface.
    expect(screen.queryByText("派活")).not.toBeInTheDocument();
    expect(screen.getByText("需要确认")).toBeInTheDocument();
    expect(screen.getAllByText("派发次数已达上限，是否继续？").length).toBeGreaterThan(0);
    // Main surface is a normal message stream: no task strip, queue card or
    // reassign controls. A running task shows as a light chat bubble instead.
    expect(screen.queryByRole("region", { name: "正在处理" })).not.toBeInTheDocument();
    expect(screen.queryByLabelText("停止该任务")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("任务操作")).not.toBeInTheDocument();
    expect(screen.getAllByTestId("avatar-agent-agent-lead").length).toBeGreaterThan(0);
    expect(screen.getByTestId("avatar-agent-agent-2")).toBeInTheDocument();

    // Header only carries the ⋯ menu; settings entries are not scattered buttons.
    expect(screen.queryByLabelText("群成员")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("群共享记忆")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("群聊设置")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("全部停止")).not.toBeInTheDocument();

    // Approval card inside the stream
    const approveButtons = screen.getAllByRole("button", { name: /批准/ });
    fireEvent.click(approveButtons[approveButtons.length - 1]!);
    await waitFor(() => expect(mocks.approve).toHaveBeenCalledWith("approval-1"));

    // Stop-all lives in the header ⋯ menu.
    openRoomMenu();
    expect(screen.getByRole("menuitem", { name: "成员管理" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "群共享记忆" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "群聊设置" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "关联项目" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "正在处理" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "删除群聊" })).toBeInTheDocument();
    clickMenuItem("全部停止");
    await waitFor(() => expect(mocks.stopAll).toHaveBeenCalled());

    // Stop + reassign + task details are tucked into the ⋯ menu dialog.
    openRoomMenu();
    clickMenuItem("正在处理");
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText("整理需求")).toBeInTheDocument();
    expect(within(dialog).getAllByText("等待确认").length).toBeGreaterThan(0);
    fireEvent.click(within(dialog).getAllByRole("button", { name: "停止" })[0]!);
    await waitFor(() => expect(mocks.stop).toHaveBeenCalledWith("task-1"));
    const reassignSelect = within(dialog).getByRole("combobox", { name: "操作" });
    fireEvent.change(reassignSelect, { target: { value: "agent-lead" } });
    await waitFor(() =>
      expect(mocks.reassign).toHaveBeenCalledWith({ taskId: "task-1", agentId: "agent-lead" }),
    );
  });

  it("flips the approval card as soon as approval succeeds", async () => {
    state.room = makeRoom({
      pending_approvals: 1,
      approvals: [
        {
          id: "approval-1",
          room_id: "room-1",
          kind: "assign",
          status: "pending",
          summary: "本群同时回复的成员已达上限（2 个）",
          created_at: NOW,
        },
      ],
    });
    state.messages = [
      {
        id: "m1",
        room_id: "room-1",
        sequence: 1,
        sender_type: "system",
        content: "本群同时回复的成员已达上限（2 个）",
        message_kind: "approval",
        metadata: { approval_id: "approval-1" },
        created_at: NOW,
      },
    ];
    mocks.approve.mockResolvedValueOnce({ id: "approval-1", status: "approved" });

    renderRoom();
    fireEvent.click(await screen.findByRole("button", { name: /批准/ }));

    // The card reflects the result without waiting for the next room poll,
    // so the action buttons are gone the moment the mutation resolves.
    expect(await screen.findByText("已批准")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /批准/ })).not.toBeInTheDocument();
  });

  it("treats an already-resolved approval as done instead of toast failure", async () => {
    state.room = makeRoom({
      pending_approvals: 1,
      approvals: [
        {
          id: "approval-1",
          room_id: "room-1",
          kind: "assign",
          status: "pending",
          summary: "本群同时回复的成员已达上限（2 个）",
          created_at: NOW,
        },
      ],
    });
    state.messages = [
      {
        id: "m1",
        room_id: "room-1",
        sequence: 1,
        sender_type: "system",
        content: "本群同时回复的成员已达上限（2 个）",
        message_kind: "approval",
        metadata: { approval_id: "approval-1" },
        created_at: NOW,
      },
    ];
    mocks.approve.mockRejectedValueOnce(
      new ApiError("pending approval not found", 404, "Not Found"),
    );

    renderRoom();
    fireEvent.click(await screen.findByRole("button", { name: /批准/ }));

    await waitFor(() => expect(mocks.approve).toHaveBeenCalledWith("approval-1"));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(toastError).not.toHaveBeenCalled();
  });

  it("advances the read cursor when the room has unread messages", async () => {
    state.room = makeRoom({ unread_count: 2, next_sequence: 12 });
    state.nextSequence = 12;
    renderRoom();
    await screen.findByText("产品小队");
    await waitFor(() => expect(markRead).toHaveBeenCalledWith(12));
  });

  it("keeps plain text input, Shift+Enter newlines and the single-chat plus menu", async () => {
    renderRoom();
    await screen.findByText("产品小队");

    expect(screen.queryByRole("button", { name: "成员" })).not.toBeInTheDocument();
    const textarea = screen.getByLabelText("群聊消息输入框") as HTMLTextAreaElement;
    expect(textarea).toHaveAttribute("placeholder", "在群里说点什么…");

    fireEvent.change(textarea, { target: { value: "第一行" } });
    fireEvent.keyDown(textarea, { key: "Enter", shiftKey: true });
    expect(mocks.send).not.toHaveBeenCalled();
    // Email-like @ is normal text, not a mention trigger.
    fireEvent.change(textarea, { target: { value: "第一行\n第二行 test@example.com" } });
    expect(
      screen.queryByRole("listbox", { name: "@成员选择器" }),
    ).not.toBeInTheDocument();

    // The bottom-left plus menu is the shared single-chat ChatAddMenu: it
    // offers file/image upload and project context.
    fireEvent.click(screen.getByRole("button", { name: "添加" }));
    expect(
      await screen.findByRole("menuitem", { name: "图片或文件" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("menuitem", { name: /项目上下文/ }),
    ).toBeInTheDocument();
    fireEvent.keyDown(document, { key: "Escape" });

    fireEvent.change(textarea, { target: { value: "普通消息" } });
    fireEvent.keyDown(textarea, { key: "Enter" });
    await waitFor(() =>
      expect(mocks.send).toHaveBeenCalledWith({
        content: "普通消息",
        replyToMessageId: undefined,
        attachmentIds: undefined,
      }),
    );
  });

  it("passes room members to the shared composer @ picker and disables single-chat-only features", async () => {
    state.room = makeRoom({
      members: [
        { agent_id: "agent-2", name: "成员乙", role: "member" },
        { agent_id: "agent-lead", name: "队长甲", role: "leader" },
      ],
    });
    renderRoom();
    await screen.findByText("产品小队");

    expect(editorProps.last?.mentionMode).toBe("room");
    expect(editorProps.last?.enableSlashCommands).toBe(false);
    expect(editorProps.last?.submitOnPlainEnter).toBe(true);
    expect(editorProps.last?.mentionRoomAriaLabel).toBe("@成员选择器");
    expect(editorProps.last?.mentionRoomEmptyLabel).toBe("没有匹配的成员");
    const items = editorProps.last?.mentionRoomItems as Array<{
      id: string;
      label: string;
      type: string;
      badge: string;
    }>;
    // Everyone is listed first, then the leader, then the remaining members.
    expect(items.map((item) => item.label)).toEqual(["所有人", "队长甲", "成员乙"]);
    expect(items[0]).toMatchObject({
      id: "all",
      type: "all",
    });
    expect(items[1]).toMatchObject({
      id: "agent-lead",
      type: "agent",
      badge: "队长",
    });
    // Agents outside the room roster are not offered.
    expect(items.some((item) => item.id === "agent-3")).toBe(false);
    // Voice input is a single-chat affordance and stays hidden in groups.
    expect(screen.queryByRole("button", { name: /语音/ })).not.toBeInTheDocument();
  });

  it("offers Me in the room @ picker for the signed-in member", async () => {
    renderRoom({ currentUserId: "user-1", currentUserName: "大王" });
    await screen.findByText("产品小队");

    const items = editorProps.last?.mentionRoomItems as Array<{
      id: string;
      label: string;
      type: string;
      description?: string;
      badge?: string;
    }>;
    expect(items.map((item) => item.label)).toEqual(["所有人", "大王", "队长甲", "成员乙"]);
    expect(items[1]).toMatchObject({
      id: "user-1",
      type: "member",
      description: "我",
      badge: "我",
    });
  });

  it("sends the canonical agent mention payload from the shared editor", async () => {
    renderRoom();
    await screen.findByText("产品小队");

    const editor = screen.getByLabelText("群聊消息输入框") as HTMLTextAreaElement;
    fireEvent.change(editor, {
      target: { value: "请 [@成员乙](mention://agent/agent-2)" },
    });
    fireEvent.keyDown(editor, { key: "Enter" });
    await waitFor(() =>
      expect(mocks.send).toHaveBeenCalledWith({
        content: "请 [@成员乙](mention://agent/agent-2)",
        replyToMessageId: undefined,
        attachmentIds: undefined,
      }),
    );
  });

  it("does not render a model picker or model capsule in group chat", async () => {
    state.room = makeRoom();
    renderRoom({
      agents: [
        {
          id: "agent-lead",
          name: "队长甲",
          model: "opencode-go/deepseek-v4",
          thinking_level: "high",
        },
        { id: "agent-2", name: "成员乙", model: "other-model" },
        { id: "agent-3", name: "成员丙" },
      ] as unknown as Agent[],
    });
    await screen.findByText("产品小队");

    expect(document.querySelector('[data-slot="chat-model-picker"]')).toBeNull();
    expect(screen.queryByRole("button", { name: /模型/ })).not.toBeInTheDocument();
    expect(screen.queryByText(/opencode-go\/deepseek-v4/)).not.toBeInTheDocument();
    expect(screen.queryByText(/高/)).not.toBeInTheDocument();
    // The shared round send button is still present.
    expect(screen.getByRole("button", { name: "发送" })).toBeInTheDocument();
  });

  it("uses the shared round send button and stops active group tasks", async () => {
    state.room = makeRoom({
      active_tasks: 1,
      tasks: [
        {
          id: "task-1",
          room_id: "room-1",
          root_task_id: "task-1",
          owner_agent_id: "agent-2",
          kind: "root",
          state: "running",
          instruction: "整理需求",
          requested_by_type: "member",
          assignment_count: 0,
          reply_count: 0,
          created_at: NOW,
          updated_at: NOW,
        },
      ],
    });
    renderRoom();
    await screen.findByText("产品小队");

    const stopButton = screen.getByRole("button", { name: "停止群内任务" });
    fireEvent.click(stopButton);
    await waitFor(() => expect(mocks.stopAll).toHaveBeenCalledTimes(1));

    // Typing swaps the same round action slot to Send while group tasks run.
    const editor = screen.getByLabelText("群聊消息输入框") as HTMLTextAreaElement;
    fireEvent.change(editor, { target: { value: "继续补充" } });
    const sendButton = screen.getByRole("button", { name: "发送" });
    expect(sendButton).not.toBeDisabled();
    expect(screen.queryByRole("button", { name: "停止群内任务" })).not.toBeInTheDocument();
  });

  it("renders and edits the linked project pill from the shared composer", async () => {
    state.room = makeRoom({ project_id: "project-1" });
    const projectList = [
      { id: "project-1", title: "企业官网" },
      { id: "project-2", title: "官网二期" },
    ] as unknown as Project[];
    renderRoom({ projects: projectList });
    await screen.findByText("产品小队");

    const trigger = screen.getByRole("button", { name: "更改项目上下文" });
    expect(trigger).toHaveTextContent("project-1");
    fireEvent.click(trigger);
    await waitFor(() =>
      expect(mocks.updateRoom).toHaveBeenCalledWith({
        project_id: "project-2",
        clear_project: false,
      }),
    );

    fireEvent.click(screen.getByRole("button", { name: "移除项目上下文" }));
    await waitFor(() =>
      expect(mocks.updateRoom).toHaveBeenCalledWith({
        project_id: null,
        clear_project: true,
      }),
    );
  });

  it("does not render a project pill for an unlinked room", async () => {
    renderRoom();
    await screen.findByText("产品小队");
    expect(
      screen.queryByRole("button", { name: "更改项目上下文" }),
    ).not.toBeInTheDocument();
  });

  it("switches and clears the group room's linked project from the plus menu", async () => {
    state.room = makeRoom({ project_id: "project-1" });
    const projectList = [
      { id: "project-1", title: "企业官网" },
      { id: "project-2", title: "官网二期" },
    ] as unknown as Project[];
    renderRoom({ projects: projectList });
    await screen.findByText("产品小队");

    fireEvent.click(screen.getByRole("button", { name: "添加" }));
    fireEvent.click(screen.getByRole("menuitem", { name: /项目上下文/ }));
    const current = await screen.findByRole("menuitem", { name: /企业官网/ });
    expect(current.querySelector(".ml-auto")).not.toBeNull();
    fireEvent.click(screen.getByRole("menuitem", { name: /官网二期/ }));
    await waitFor(() =>
      expect(mocks.updateRoom).toHaveBeenCalledWith({
        project_id: "project-2",
        clear_project: false,
      }),
    );

    fireEvent.click(screen.getByRole("button", { name: "添加" }));
    fireEvent.click(screen.getByRole("menuitem", { name: /项目上下文/ }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "移除项目上下文" }));
    await waitFor(() =>
      expect(mocks.updateRoom).toHaveBeenCalledWith({
        project_id: null,
        clear_project: true,
      }),
    );
  });

  it("restores the draft and shows a toast when sending fails", async () => {
    mocks.send.mockRejectedValueOnce(new Error("网络异常"));
    renderRoom();
    await screen.findByText("产品小队");
    const textarea = screen.getByLabelText("群聊消息输入框") as HTMLTextAreaElement;
    fireEvent.change(textarea, { target: { value: "在吗" } });
    fireEvent.click(screen.getByRole("button", { name: "发送" }));
    await waitFor(() => expect(toastError).toHaveBeenCalledWith("发送失败"));
    expect(textarea.value).toBe("在吗");
  });

  it("supports viewing, adding, editing and clearing room memories with guards", async () => {
    state.memories = [
      {
        id: "mem-1",
        room_id: "room-1",
        text: "客户叫老王，偏好中文",
        origin: "manual",
        protected: true,
        layer: "essential",
        version: 1,
        created_at: NOW,
        updated_at: NOW,
      },
      {
        id: "mem-2",
        room_id: "room-1",
        text: "官网配色以蓝色为主",
        origin: "automatic",
        protected: false,
        layer: "searchable",
        version: 1,
        created_at: NOW,
        updated_at: NOW,
      },
    ];
    mocks.createMemory.mockResolvedValue({});
    mocks.updateMemory.mockResolvedValue({});
    renderRoom();
    await screen.findByText("产品小队");

    openRoomMenu();
    clickMenuItem("群共享记忆");
    expect(await screen.findByText("客户叫老王，偏好中文")).toBeInTheDocument();
    expect(screen.getByText("人工内容（自动整理不会覆盖）")).toBeInTheDocument();
    expect(screen.getByText("自动整理")).toBeInTheDocument();
    expect(screen.getAllByText("常驻").length).toBeGreaterThan(0);
    expect(screen.getAllByText("按需").length).toBeGreaterThan(0);
    expect(
      screen.getByText("常驻 1 条（已用 42/8000 字节）· 按需 1 条"),
    ).toBeInTheDocument();
    expect(screen.getByText("共 2/32 条，每条最多 500 字")).toBeInTheDocument();

    // Add memory
    const addInput = screen.getByLabelText("新增群记忆");
    expect(screen.getByRole("button", { name: "添加" })).toBeDisabled();
    fireEvent.change(addInput, { target: { value: "新的群事实" } });
    fireEvent.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(mocks.createMemory).toHaveBeenCalledWith("新的群事实"));

    // Edit memory
    fireEvent.click(screen.getAllByLabelText("编辑记忆")[0]!);
    const editInput = screen.getByLabelText("编辑群记忆");
    fireEvent.change(editInput, { target: { value: "客户叫王先生" } });
    fireEvent.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(mocks.updateMemory).toHaveBeenCalledWith({ id: "mem-1", text: "客户叫王先生" }));

    // Delete memory requires confirmation
    fireEvent.click(screen.getAllByLabelText("删除记忆")[1]!);
    const deleteDialog = await screen.findByRole("alertdialog");
    fireEvent.click(within(deleteDialog).getByRole("button", { name: "删除" }));
    await waitFor(() => expect(mocks.removeMemory).toHaveBeenCalledWith("mem-2"));

    // Clearing all memories also requires confirmation
    fireEvent.click(screen.getByRole("button", { name: "清空" }));
    const clearDialog = await screen.findByRole("alertdialog");
    fireEvent.click(within(clearDialog).getByRole("button", { name: "清空" }));
    await waitFor(() => expect(mocks.clearMemories).toHaveBeenCalled());
  });

  it("does not clear memories when the confirmation is cancelled", async () => {
    state.memories = [
      {
        id: "mem-1",
        room_id: "room-1",
        text: "一条记忆",
        origin: "manual",
        protected: true,
        layer: "essential",
        version: 1,
        created_at: NOW,
        updated_at: NOW,
      },
    ];
    renderRoom();
    await screen.findByText("产品小队");
    openRoomMenu();
    clickMenuItem("群共享记忆");
    fireEvent.click(await screen.findByRole("button", { name: "清空" }));
    const dialog = await screen.findByRole("alertdialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "取消" }));
    expect(mocks.clearMemories).not.toHaveBeenCalled();
  });

  it("adds, removes and syncs members with confirm and error toasts", async () => {
    mocks.addMember.mockResolvedValue({});
    mocks.removeMember.mockResolvedValue({});
    mocks.syncMembers.mockResolvedValue({});
    renderRoom();
    await screen.findByText("产品小队");

    openRoomMenu();
    clickMenuItem("成员管理");
    // Leader cannot be removed
    const removeButtons = screen.getAllByRole("button", { name: "移除" });
    expect(removeButtons).toHaveLength(1);

    fireEvent.click(removeButtons[0]!);
    const removeDialog = await screen.findByRole("alertdialog");
    expect(within(removeDialog).getByText("从群聊中移除「成员乙」？")).toBeInTheDocument();
    fireEvent.click(within(removeDialog).getByRole("button", { name: "移除" }));
    await waitFor(() => expect(mocks.removeMember).toHaveBeenCalledWith("agent-2"));

    const addSelect = screen.getByLabelText("添加成员") as HTMLSelectElement;
    expect(Array.from(addSelect.options).map((o) => o.text)).toContain("成员丙");
    fireEvent.change(addSelect, { target: { value: "agent-3" } });
    fireEvent.click(screen.getByRole("button", { name: "加入群聊" }));
    await waitFor(() => expect(mocks.addMember).toHaveBeenCalledWith("agent-3"));

    fireEvent.click(screen.getByRole("button", { name: /同步小队成员/ }));
    await waitFor(() => expect(mocks.syncMembers).toHaveBeenCalled());
    expect(toastSuccess).toHaveBeenCalledWith("已同步小队成员");
  });

  it("restarts a member session from the member dialog after confirmation", async () => {
    mocks.continueSession.mockResolvedValue({});
    renderRoom();
    await screen.findByText("产品小队");

    openRoomMenu();
    clickMenuItem("成员管理");
    const continueButtons = screen.getAllByRole("button", { name: "重新开始" });
    expect(continueButtons).toHaveLength(2);

    fireEvent.click(continueButtons[1]!);
    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByText(/成员乙/)).toBeInTheDocument();
    fireEvent.click(within(dialog).getByRole("button", { name: "重新开始" }));
    await waitFor(() => expect(mocks.continueSession).toHaveBeenCalledWith("agent-2"));
    expect(toastSuccess).toHaveBeenCalledWith("已为「成员乙」重新开始会话");
  });

  it("renames the room inline from the header title", async () => {
    mocks.updateRoom.mockResolvedValue({});
    renderRoom();
    await screen.findByText("产品小队");
    fireEvent.click(screen.getByRole("button", { name: "产品小队" }));
    const input = screen.getByLabelText("重命名群聊");
    fireEvent.change(input, { target: { value: "新群名" } });
    fireEvent.keyDown(input, { key: "Enter" });
    await waitFor(() => expect(mocks.updateRoom).toHaveBeenCalledWith({ title: "新群名" }));
    expect(toastSuccess).toHaveBeenCalledWith("已重命名群聊");
  });

  it("validates and saves room settings and project link from the ⋯ menu", async () => {
    mocks.updateRoom.mockResolvedValue({});
    renderRoom();
    await screen.findByText("产品小队");

    openRoomMenu();
    clickMenuItem("群聊设置");
    const titleInput = screen.getByLabelText("群聊名称");
    fireEvent.change(titleInput, { target: { value: "   " } });
    expect(screen.getByRole("button", { name: "保存设置" })).toBeDisabled();

    fireEvent.change(titleInput, { target: { value: "新标题" } });
    fireEvent.change(screen.getByLabelText("群聊说明"), { target: { value: "额外规则" } });
    fireEvent.click(screen.getByRole("button", { name: "保存设置" }));
    await waitFor(() =>
      expect(mocks.updateRoom).toHaveBeenCalledWith({
        title: "新标题",
        instructions: "额外规则",
      }),
    );
    expect(toastSuccess).toHaveBeenCalledWith("已保存群聊设置");

    // Project linking has its own entry in the same ⋯ menu.
    openRoomMenu();
    clickMenuItem("关联项目");
    const projectSelect = screen.getByRole("combobox", { name: "关联项目" }) as HTMLSelectElement;
    fireEvent.change(projectSelect, { target: { value: "project-1" } });
    fireEvent.click(screen.getByRole("button", { name: "保存设置" }));
    await waitFor(() =>
      expect(mocks.updateRoom).toHaveBeenLastCalledWith({
        project_id: "project-1",
        clear_project: false,
      }),
    );

    // Clearing the project sends clear_project so the backend detaches it.
    openRoomMenu();
    clickMenuItem("关联项目");
    fireEvent.change(screen.getByRole("combobox", { name: "关联项目" }), { target: { value: "" } });
    fireEvent.click(screen.getByRole("button", { name: "保存设置" }));
    await waitFor(() =>
      expect(mocks.updateRoom).toHaveBeenLastCalledWith({
        project_id: null,
        clear_project: true,
      }),
    );
  });

  it("deletes the room from the ⋯ menu after confirmation", async () => {
    const onDeleted = vi.fn();
    mocks.deleteRoom.mockResolvedValue(undefined);
    renderRoom({ onDeleted });
    await screen.findByText("产品小队");

    openRoomMenu();
    clickMenuItem("删除群聊");
    const deleteDialog = await screen.findByRole("alertdialog");
    expect(within(deleteDialog).getByText(/删除群聊「产品小队」/)).toBeInTheDocument();
    fireEvent.click(within(deleteDialog).getByRole("button", { name: "删除群聊" }));
    await waitFor(() => expect(mocks.deleteRoom).toHaveBeenCalledWith("room-1"));
    await waitFor(() => expect(onDeleted).toHaveBeenCalled());
  });

  it("shows a toast when a member mutation fails", async () => {
    mocks.syncMembers.mockRejectedValueOnce(new Error("squad not found"));
    renderRoom();
    await screen.findByText("产品小队");
    openRoomMenu();
    clickMenuItem("成员管理");
    fireEvent.click(screen.getByRole("button", { name: /同步小队成员/ }));
    await waitFor(() => expect(toastError).toHaveBeenCalledWith("同步小队成员失败"));
  });

  it("shows the assigning hint while duty routing is in flight and swaps to the live task row", async () => {
    state.messages = [
      {
        id: "m1",
        room_id: "room-1",
        sequence: 1,
        sender_type: "member",
        sender_id: "user-1",
        content: "这个合作方案想请两位都出出主意",
        message_kind: "message",
        created_at: NOW,
      },
    ];
    state.room = makeRoom({ routing: true, active_tasks: 0, tasks: [] });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderRoom({}, client);

    expect(await screen.findByText(zhChat.room.list.assigning)).toBeInTheDocument();
    const hint = document.querySelector("[data-room-routing-hint]");
    expect(hint).not.toBeNull();
    expect(hint?.querySelector('[data-slot="spinner"]')).not.toBeNull();
    // The hint never names an agent.
    expect(hint).not.toHaveTextContent("队长甲");
    expect(hint).not.toHaveTextContent("成员乙");
    expect(screen.queryByText("成员乙 正在输入…")).not.toBeInTheDocument();

    // Dispatch completed: routing clears and the target member's live row appears.
    const agentTaskId = "33333333-3333-4333-8333-333333333333";
    listTaskMessages.mockResolvedValue([]);
    state.room = makeRoom({
      routing: false,
      active_tasks: 1,
      tasks: [
        {
          id: "task-routed",
          room_id: "room-1",
          root_task_id: "task-routed",
          owner_agent_id: "agent-2",
          agent_task_id: agentTaskId,
          kind: "root",
          state: "queued",
          instruction: "这个合作方案想请两位都出出主意",
          requested_by_type: "member",
          assignment_count: 0,
          reply_count: 0,
          created_at: NOW,
          updated_at: NOW,
        },
      ],
    });
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["test-room"] });
    });
    await waitFor(() => expect(document.querySelector("[data-room-routing-hint]")).toBeNull());
    const live = await waitFor(() => {
      const node = document.querySelector(`[data-room-live-task="${agentTaskId}"]`);
      expect(node).not.toBeNull();
      return node as HTMLElement;
    });
    expect(within(live).getByText("成员乙")).toBeInTheDocument();
  });

  it("clears the assigning hint when routing falls back without a visible task", async () => {
    state.messages = [
      {
        id: "m1",
        room_id: "room-1",
        sequence: 1,
        sender_type: "member",
        sender_id: "user-1",
        content: "这个合作方案想请两位都出出主意",
        message_kind: "message",
        created_at: NOW,
      },
    ];
    state.room = makeRoom({ routing: true, active_tasks: 0, tasks: [] });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderRoom({}, client);
    expect(await screen.findByText(zhChat.room.list.assigning)).toBeInTheDocument();

    state.room = makeRoom({ routing: false, active_tasks: 0, tasks: [] });
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["test-room"] });
    });
    await waitFor(() => expect(document.querySelector("[data-room-routing-hint]")).toBeNull());
    expect(screen.queryByText(zhChat.room.list.assigning)).not.toBeInTheDocument();
  });

  it("streams a running room task timeline and replaces it with the persisted reply without duplicates", async () => {
    const agentTaskId = "11111111-1111-4111-8111-111111111111";
    listTaskMessages.mockResolvedValue([
      {
        task_id: agentTaskId,
        issue_id: "",
        seq: 1,
        type: "text",
        content: "正在梳理预登记流程",
      } as TaskMessagePayload,
    ]);
    state.room = makeRoom({
      active_tasks: 1,
      tasks: [
        {
          id: "task-live",
          room_id: "room-1",
          root_task_id: "task-live",
          owner_agent_id: "agent-lead",
          agent_task_id: agentTaskId,
          kind: "root",
          state: "running",
          instruction: "聊一下预登记流程",
          requested_by_type: "member",
          assignment_count: 0,
          reply_count: 0,
          created_at: NOW,
          updated_at: NOW,
        },
      ],
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderRoom({}, client);

    expect(await screen.findByText("正在梳理预登记流程")).toBeInTheDocument();
    expect(document.querySelector(`[data-room-live-task="${agentTaskId}"]`)).not.toBeNull();
    expect(listTaskMessages).toHaveBeenCalledWith(agentTaskId);
    await act(async () => {
      await Promise.resolve();
    });

    // Realtime task:message updates land in the shared task-messages cache.
    act(() => {
      client.setQueryData<TaskMessagePayload[]>(
        chatKeys.taskMessages(agentTaskId),
        (old = []) => [
          ...old,
          {
            task_id: agentTaskId,
            issue_id: "",
            seq: 2,
            type: "text",
            content: "正在生成最终回复",
          } as TaskMessagePayload,
        ],
      );
    });
    expect(await screen.findByText(/正在生成最终回复/)).toBeInTheDocument();

    // The completion message is persisted with task_id = agent task id; the
    // live row must disappear even before the room detail poll removes the task.
    state.messages = [
      {
        id: "reply-1",
        room_id: "room-1",
        sequence: 2,
        sender_type: "agent",
        sender_id: "agent-lead",
        content: "最终回复：已经完成",
        task_id: agentTaskId,
        message_kind: "message",
        created_at: NOW,
      },
    ];
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["test-messages"] });
    });

    await waitFor(() =>
      expect(document.querySelector(`[data-room-live-task="${agentTaskId}"]`)).toBeNull(),
    );
    expect(screen.queryByText(/正在梳理预登记流程/)).not.toBeInTheDocument();
    expect(screen.getAllByText("最终回复：已经完成")).toHaveLength(1);
  });

  it("keeps the elapsed status pill when a legacy runtime streams no task messages", async () => {
    const agentTaskId = "22222222-2222-4222-8222-222222222222";
    listTaskMessages.mockResolvedValue([]);
    state.room = makeRoom({
      active_tasks: 1,
      tasks: [
        {
          id: "task-legacy",
          room_id: "room-1",
          root_task_id: "task-legacy",
          owner_agent_id: "agent-lead",
          agent_task_id: agentTaskId,
          kind: "root",
          state: "running",
          instruction: "老运行时任务",
          requested_by_type: "member",
          assignment_count: 0,
          reply_count: 0,
          created_at: NOW,
          updated_at: NOW,
        },
      ],
    });
    renderRoom();

    const live = await waitFor(() => {
      const node = document.querySelector(`[data-room-live-task="${agentTaskId}"]`);
      expect(node).not.toBeNull();
      return node as HTMLElement;
    });
    expect(within(live).getByText("队长甲")).toBeInTheDocument();
    expect(within(live).getAllByText("思考中").length).toBeGreaterThan(0);
    expect(within(live).getByText(/· /)).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "正在处理" })).not.toBeInTheDocument();
  });

  it("renders persisted room messages as rich markdown without raw syntax", async () => {
    state.messages = [
      {
        id: "md-1",
        room_id: "room-1",
        sequence: 1,
        sender_type: "agent",
        sender_id: "agent-lead",
        content:
          "## 方案概要\n\n**重点结论**\n\n- 第一项\n- 第二项\n\n| 模块 | 落点 |\n| --- | --- |\n| 签到 | 门票列表 |\n\n```\nconst answer = 42;\n```",
        message_kind: "message",
        created_at: NOW,
      },
    ];
    renderRoom();
    await screen.findByText("产品小队");

    expect(screen.queryByText("**重点结论**")).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain("| --- |");
    expect(screen.getByRole("heading", { name: "方案概要" })).toBeInTheDocument();
    expect(screen.getByText("重点结论").tagName).toBe("STRONG");
    expect(document.querySelector("table")).not.toBeNull();
    expect(document.querySelector("pre")).not.toBeNull();
  });

  it("shows the real wait reason in chat and keeps details in the ⋯ task dialog", async () => {
    const waitReason =
      "当前电脑运行的是旧版 Multica，一次只能执行一个任务；等前一个任务结束后会自动开始。";
    state.room = makeRoom({
      active_tasks: 1,
      tasks: [
        {
          id: "task-queued",
          room_id: "room-1",
          root_task_id: "task-queued",
          owner_agent_id: "agent-lead",
          kind: "root",
          state: "queued",
          instruction: "再回答一次",
          requested_by_type: "member",
          assignment_count: 0,
          reply_count: 0,
          wait_reason: waitReason,
          created_at: NOW,
          updated_at: NOW,
        },
      ],
    });
    renderRoom();
    await screen.findByText("产品小队");

    expect(screen.getByText(waitReason)).toBeInTheDocument();
    expect(screen.queryByText("正在处理上一条，稍后回复…")).not.toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "正在处理" })).not.toBeInTheDocument();

    openRoomMenu();
    clickMenuItem("正在处理");
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getAllByText(waitReason).length).toBeGreaterThan(0);
    expect(within(dialog).getByText("再回答一次")).toBeInTheDocument();
  });

  it("renders the real backing wait state for waiting_local_directory without the generic queued hint", async () => {
    const waitReason = "正在等待「设计稿目录 (held by task abc12345)」释放后再回复；占用它的任务结束后会自动开始。";
    state.room = makeRoom({
      active_tasks: 1,
      tasks: [
        {
          id: "task-waiting-dir",
          room_id: "room-1",
          root_task_id: "task-waiting-dir",
          owner_agent_id: "agent-lead",
          kind: "root",
          state: "running",
          queue_status: "waiting_local_directory",
          instruction: "看下本地目录",
          requested_by_type: "member",
          assignment_count: 0,
          reply_count: 0,
          wait_reason: waitReason,
          created_at: NOW,
          updated_at: NOW,
        },
      ],
    });
    renderRoom();
    await screen.findByText("产品小队");

    expect(screen.getByText(waitReason)).toBeInTheDocument();
    expect(screen.queryByText("正在处理上一条，稍后回复…")).not.toBeInTheDocument();
    expect(document.querySelector('[data-room-live-task=""]')).not.toBeNull();
  });

  it("falls back to the generic queued hint when no wait reason is provided", async () => {
    state.room = makeRoom({
      active_tasks: 1,
      tasks: [
        {
          id: "task-queued",
          room_id: "room-1",
          root_task_id: "task-queued",
          owner_agent_id: "agent-lead",
          kind: "root",
          state: "queued",
          instruction: "再回答一次",
          requested_by_type: "member",
          assignment_count: 0,
          reply_count: 0,
          created_at: NOW,
          updated_at: NOW,
        },
      ],
    });
    renderRoom();
    await screen.findByText("产品小队");

    expect(screen.getByText("正在处理上一条，稍后回复…")).toBeInTheDocument();
  });

  it("persists room drafts per room across remounts and clears them after send", async () => {
    const first = renderRoom();
    await screen.findByText("产品小队");
    const textarea = screen.getByLabelText("群聊消息输入框") as HTMLTextAreaElement;
    fireEvent.change(textarea, { target: { value: "未发送的草稿" } });
    expect(useChatStore.getState().inputDrafts["room:room-1"]).toBe("未发送的草稿");
    first.unmount();

    // A fresh mount (refresh/navigation) restores the same room's draft.
    const second = renderRoom();
    await screen.findByText("产品小队");
    expect(
      (screen.getByLabelText("群聊消息输入框") as HTMLTextAreaElement).value,
    ).toBe("未发送的草稿");

    // Another room gets its own empty slot.
    second.unmount();
    renderRoom({ roomId: "room-2" });
    await screen.findByText("产品小队");
    expect(
      (screen.getByLabelText("群聊消息输入框") as HTMLTextAreaElement).value,
    ).toBe("");
  });

  it("clears the persisted draft after a successful send", async () => {
    renderRoom();
    await screen.findByText("产品小队");
    const textarea = screen.getByLabelText("群聊消息输入框") as HTMLTextAreaElement;
    fireEvent.change(textarea, { target: { value: "发出去的草稿" } });
    mocks.send.mockResolvedValueOnce({});
    fireEvent.click(screen.getByRole("button", { name: "发送" }));
    await waitFor(() => expect(mocks.send).toHaveBeenCalled());
    expect(useChatStore.getState().inputDrafts["room:room-1"]).toBeUndefined();
  });

  it("uploads pasted attachments and sends their ids", async () => {
    renderRoom();
    await screen.findByText("产品小队");
    const textarea = screen.getByLabelText("群聊消息输入框") as HTMLTextAreaElement;
    const file = new File(["data"], "photo.png", { type: "image/png" });
    fireEvent.paste(textarea, { clipboardData: { files: [file], items: [] } });
    await waitFor(() => expect(uploadFileMock).toHaveBeenCalledTimes(1));
    expect(uploadFileMock.mock.calls[0]?.[0]).toBe(file);
    // No chat_session_id context for room uploads: they stay room-scoped and
    // are bound to the group message on send.
    expect(uploadFileMock.mock.calls[0]?.[1]).toEqual({
      issueId: undefined,
      commentId: undefined,
      chatSessionId: undefined,
    });
    fireEvent.click(screen.getByRole("button", { name: "发送" }));
    await waitFor(() =>
      expect(mocks.send).toHaveBeenCalledWith({
        content: "",
        replyToMessageId: undefined,
        attachmentIds: ["att-1"],
      }),
    );
  });

  it("renders attachment cards and quoted replies, and sends reply_to_message_id", async () => {
    state.messages = [
      {
        id: "m1",
        room_id: "room-1",
        sequence: 1,
        sender_type: "agent",
        sender_id: "agent-lead",
        content: "原消息内容",
        message_kind: "message",
        created_at: NOW,
      },
      {
        id: "m2",
        room_id: "room-1",
        sequence: 2,
        sender_type: "member",
        sender_id: "user-1",
        content: "",
        reply_to_message_id: "m1",
        message_kind: "message",
        attachments: [
          {
            id: "att-m2",
            filename: "截图.png",
            content_type: "image/png",
            size_bytes: 12,
            url: "https://cdn.example.com/shot.png",
            download_url: "/api/attachments/att-m2/download",
            markdown_url: "/api/attachments/att-m2/download",
          } as never,
        ],
        created_at: NOW,
      },
    ];
    renderRoom();
    await screen.findByText("产品小队");
    expect(
      within(screen.getByTestId("room-message-m1")).getByText("原消息内容"),
    ).toBeInTheDocument();
    const quoted = screen.getByTestId("room-message-m2").querySelector('[data-testid="room-quoted-message"]');
    expect(quoted?.textContent).toContain("原消息内容");

    const firstRow = screen.getByTestId("room-message-m1");
    fireEvent.click(within(firstRow).getByRole("button", { name: "回复" }));
    expect(screen.getByTestId("room-reply-preview").textContent).toContain("原消息内容");
    const textarea = screen.getByLabelText("群聊消息输入框") as HTMLTextAreaElement;
    fireEvent.change(textarea, { target: { value: "引用回复" } });
    mocks.send.mockResolvedValueOnce({});
    fireEvent.click(screen.getByRole("button", { name: "发送" }));
    await waitFor(() =>
      expect(mocks.send).toHaveBeenCalledWith({
        content: "引用回复",
        replyToMessageId: "m1",
        attachmentIds: undefined,
      }),
    );
  });

  it("copies a message and loads older history pages", async () => {
    state.messages = [
      { id: "m6", room_id: "room-1", sequence: 6, sender_type: "agent", sender_id: "agent-lead", content: "较新消息", message_kind: "message", created_at: NOW },
      { id: "m7", room_id: "room-1", sequence: 7, sender_type: "member", sender_id: "user-1", content: "最新消息", message_kind: "message", created_at: NOW },
    ];
    state.hasMore = true;
    listOlderMessagesMock.mockResolvedValueOnce({
      messages: [
        { id: "m5", room_id: "room-1", sequence: 5, sender_type: "agent", sender_id: "agent-lead", content: "更早的消息", message_kind: "message", created_at: NOW },
      ],
      next_sequence: 10,
      has_more: true,
    });
    renderRoom();
    await screen.findByText("产品小队");

    const row = screen.getByTestId("room-message-m7");
    fireEvent.click(within(row).getByRole("button", { name: "复制" }));
    await waitFor(() => expect(copyTextMock).toHaveBeenCalledWith("最新消息"));
    expect(toastSuccess).toHaveBeenCalledWith("已复制");

    fireEvent.click(screen.getByRole("button", { name: "加载更早消息" }));
    await waitFor(() =>
      expect(listOlderMessagesMock).toHaveBeenCalledWith("room-1", {
        before_sequence: 6,
        limit: 50,
      }),
    );
    expect(await screen.findByText("更早的消息")).toBeInTheDocument();
  });

  it("pins to the bottom when messages resolve before the room body mounts", async () => {
    const frames = stubFrames();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    state.room = null;
    state.messages = makeMessages(80);
    renderRoom({}, client);

    await waitFor(() => expect(client.getQueryData(["test-messages"])).toBeDefined());
    expect(screen.queryByTestId("room-message-list")).toBeNull();

    state.room = makeRoom();
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["test-room"] });
    });
    const list = await screen.findByTestId("room-message-list");
    installScrollMetrics(list, { scrollHeight: 5000, clientHeight: 500, scrollTop: 0 });
    await act(async () => {
      frames.flush();
    });

    expect(list.scrollTop).toBe(4500);
  });

  it("follows async content growth only while the reader stays at the live end", async () => {
    const frames = stubFrames();
    const resize = stubResizeObserver();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    state.room = makeRoom();
    state.messages = makeMessages(100);
    renderRoom({}, client);

    const list = await screen.findByTestId("room-message-list");
    const metrics = { scrollHeight: 5000, clientHeight: 500, scrollTop: 0 };
    installScrollMetrics(list, metrics);
    await act(async () => {
      frames.flush();
    });
    expect(list.scrollTop).toBe(4500);

    // Content grows before the initial programmatic scroll event is delivered;
    // that stale scroll event must not release the follow before the observer
    // re-pins.
    metrics.scrollHeight = 5200;
    fireEvent.scroll(list);
    expect(list.scrollTop).toBe(4500);
    await act(async () => {
      resize.fire();
      frames.flush();
    });
    expect(list.scrollTop).toBe(4700);

    // An image/Markdown block arrives after the initial pin.
    metrics.scrollHeight = 6200;
    await act(async () => {
      resize.fire();
      frames.flush();
    });
    expect(list.scrollTop).toBe(5700);

    // Reader scrolls up: later growth and new messages must not pull them back.
    list.scrollTop = 1200;
    fireEvent.scroll(list);
    metrics.scrollHeight = 7000;
    await act(async () => {
      resize.fire();
      frames.flush();
    });
    expect(list.scrollTop).toBe(1200);

    state.messages = [...state.messages, { ...makeMessages(101)[100]! }];
    await act(async () => {
      client.setQueryData(["test-messages"], {
        messages: state.messages,
        next_sequence: 102,
        has_more: false,
      });
      frames.flush();
    });
    expect(list.scrollTop).toBe(1200);

    // Returning to the bottom re-engages following for later growth.
    list.scrollTop = 6500;
    fireEvent.scroll(list);
    metrics.scrollHeight = 7600;
    await act(async () => {
      resize.fire();
      frames.flush();
    });
    expect(list.scrollTop).toBe(7100);
  });

  it("keeps the reading position when loading older history", async () => {
    const frames = stubFrames();
    const resize = stubResizeObserver();
    state.room = makeRoom();
    state.hasMore = true;
    state.messages = [
      { id: "m6", room_id: "room-1", sequence: 6, sender_type: "agent", sender_id: "agent-lead", content: "较新消息", message_kind: "message", created_at: NOW },
      { id: "m7", room_id: "room-1", sequence: 7, sender_type: "member", sender_id: "user-1", content: "最新消息", message_kind: "message", created_at: NOW },
    ];
    const metrics = { scrollHeight: 3000, clientHeight: 500, scrollTop: 0 };
    listOlderMessagesMock.mockImplementationOnce(async () => {
      metrics.scrollHeight = 3600;
      return {
        messages: [
          { id: "m5", room_id: "room-1", sequence: 5, sender_type: "agent", sender_id: "agent-lead", content: "更早的消息", message_kind: "message", created_at: NOW },
        ],
        next_sequence: 10,
        has_more: true,
      };
    });
    renderRoom();

    const list = await screen.findByTestId("room-message-list");
    installScrollMetrics(list, metrics);
    await act(async () => {
      frames.flush();
    });
    expect(list.scrollTop).toBe(2500);

    list.scrollTop = 0;
    fireEvent.scroll(list);
    expect(await screen.findByText("更早的消息")).toBeInTheDocument();
    await waitFor(() =>
      expect(listOlderMessagesMock).toHaveBeenCalledWith("room-1", {
        before_sequence: 6,
        limit: 50,
      }),
    );
    expect(list.scrollTop).toBe(600);

    metrics.scrollHeight = 4200;
    await act(async () => {
      resize.fire();
      frames.flush();
    });
    expect(list.scrollTop).toBe(600);
  });

  it("pins again when switching rooms with the same message count", async () => {
    const frames = stubFrames();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    state.room = makeRoom({ id: "room-1" });
    state.messages = makeMessages(30);
    const view = renderRoom({ roomId: "room-1" }, client);

    const list = await screen.findByTestId("room-message-list");
    installScrollMetrics(list, { scrollHeight: 3500, clientHeight: 500, scrollTop: 0 });
    await act(async () => {
      frames.flush();
    });
    expect(list.scrollTop).toBe(3000);

    list.scrollTop = 400;
    fireEvent.scroll(list);
    state.room = makeRoom({ id: "room-2" });
    await act(async () => {
      client.setQueryData(["test-room"], state.room);
    });
    view.rerender(
      <QueryClientProvider client={client}>
        <I18nProvider locale="zh-Hans" resources={TEST_RESOURCES}>
          <ChatRoomView
            wsId="ws-1"
            roomId="room-2"
            agents={agents}
            projects={projects}
            squads={[squad as unknown as import("@multica/core/types").Squad]}
          />
        </I18nProvider>
      </QueryClientProvider>,
    );
    await act(async () => {
      frames.flush();
    });

    expect(list.scrollTop).toBe(3000);
  });

  it("handles an empty message list without errors", async () => {
    const frames = stubFrames();
    state.room = makeRoom();
    state.messages = [];
    renderRoom();

    const list = await screen.findByTestId("room-message-list");
    installScrollMetrics(list, { scrollHeight: 432, clientHeight: 432, scrollTop: 0 });
    await act(async () => {
      frames.flush();
    });

    expect(screen.getByText("还没有消息，在群里打个招呼吧。")).toBeInTheDocument();
    expect(list.scrollTop).toBe(0);
  });

  it("searches group history, shows highlighted snippets and jumps to the original message", async () => {
    const target = makeMessages(3)[1]!;
    target.content = "我们决定下周一上线";
    state.messages = [makeMessages(3)[0]!, target, makeMessages(3)[2]!];
    searchMessagesMock.mockResolvedValue({
      results: [{ ...target, sender_name: "成员乙", snippet: "…我们决定下周一上线…" }],
      has_more: false,
    });
    renderRoom();
    await screen.findByText("我们决定下周一上线");
    fireEvent.click(screen.getByRole("button", { name: "搜索聊天记录" }));
    fireEvent.change(screen.getByTestId("room-search-input"), { target: { value: "上线" } });
    fireEvent.change(screen.getByLabelText("任务 ID"), { target: { value: "task-9" } });
    fireEvent.change(screen.getByLabelText("开始日期"), { target: { value: "2026-12-16" } });
    fireEvent.click(screen.getByRole("button", { name: "搜索" }));
    const result = await screen.findByTestId(`room-search-result-${target.id}`);
    expect(searchMessagesMock).toHaveBeenCalledWith(
      "room-1",
      expect.objectContaining({
        q: "上线",
        task_id: "task-9",
        from: new Date("2026-12-16T00:00:00").toISOString(),
        limit: 30,
      }),
    );
    expect(within(result).getByText("上线")).toBeInTheDocument();
    fireEvent.click(result);
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    const row = document.getElementById(`room-message-${target.id}`);
    expect(row).not.toBeNull();
    expect(row!.className).toContain("ring-2");
  });

  it("creates a group routine from the settings dialog", async () => {
    renderRoom();
    await screen.findByText("产品小队");
    openRoomMenu();
    clickMenuItem("群定时任务");
    await screen.findByText("新建定时任务");
    // Common fields carry visible labels and hints, while advanced settings
    // stay folded until asked for.
    expect(screen.getByLabelText("到点后让群里做什么")).toBeInTheDocument();
    expect(screen.getByLabelText("多久执行一次")).toBeInTheDocument();
    expect(screen.getByLabelText("由谁回复")).toBeInTheDocument();
    expect(screen.getByText("更多设置")).toBeInTheDocument();
    expect(screen.queryByLabelText("任务名称")).not.toBeInTheDocument();
    expect(screen.getByText("每 5 分钟执行一次", { exact: false })).toBeInTheDocument();
    expect(screen.queryByDisplayValue("300")).not.toBeInTheDocument();
    expect(screen.getByLabelText("多久执行一次")).toHaveDisplayValue("固定间隔");
    fireEvent.change(screen.getByLabelText("到点后让群里做什么"), {
      target: { value: "提醒大家写日报" },
    });
    fireEvent.click(screen.getByRole("button", { name: "创建定时任务" }));
    await waitFor(() =>
      expect(mocks.createRoutine).toHaveBeenCalledWith(
        expect.objectContaining({
          instruction: "提醒大家写日报",
          schedule_type: "interval",
          interval_seconds: 300,
          timezone: "Asia/Shanghai",
          target_mode: "route",
          missed_policy: "skip",
        }),
      ),
    );
  });

  it("creates a daily routine and a member-targeted routine from human-readable controls", async () => {
    renderRoom();
    await screen.findByText("产品小队");
    openRoomMenu();
    clickMenuItem("群定时任务");
    await screen.findByText("新建定时任务");
    fireEvent.change(screen.getByLabelText("到点后让群里做什么"), {
      target: { value: "每天晚上汇总进度" },
    });
    fireEvent.change(screen.getByLabelText("多久执行一次"), { target: { value: "daily" } });
    fireEvent.change(screen.getByLabelText("时间"), { target: { value: "18:30" } });
    fireEvent.click(screen.getByRole("button", { name: "更多设置" }));
    expect(screen.getByLabelText("时区")).toHaveDisplayValue(/北京时间/);
    fireEvent.change(screen.getByLabelText("任务名称"), { target: { value: "晚间汇总" } });
    fireEvent.change(screen.getByLabelText("由谁回复"), { target: { value: "members" } });
    fireEvent.click(screen.getByRole("checkbox", { name: "队长甲" }));
    fireEvent.click(screen.getByRole("button", { name: "创建定时任务" }));
    await waitFor(() =>
      expect(mocks.createRoutine).toHaveBeenCalledWith(
        expect.objectContaining({
          name: "晚间汇总",
          instruction: "每天晚上汇总进度",
          schedule_type: "cron",
          cron_expression: "30 18 * * *",
          timezone: "Asia/Shanghai",
          target_mode: "members",
          target_agent_ids: ["agent-lead"],
        }),
      ),
    );
  });

  it("keeps weekly and interval unit conversion human-readable", async () => {
    renderRoom();
    await screen.findByText("产品小队");
    openRoomMenu();
    clickMenuItem("群定时任务");
    await screen.findByText("新建定时任务");
    fireEvent.change(screen.getByLabelText("到点后让群里做什么"), {
      target: { value: "每周一提醒写周报" },
    });
    fireEvent.change(screen.getByLabelText("多久执行一次"), { target: { value: "weekly" } });
    fireEvent.change(screen.getByLabelText("星期"), { target: { value: "1" } });
    fireEvent.change(screen.getByLabelText("时间"), { target: { value: "09:00" } });
    fireEvent.click(screen.getByRole("button", { name: "创建定时任务" }));
    await waitFor(() =>
      expect(mocks.createRoutine).toHaveBeenCalledWith(
        expect.objectContaining({
          schedule_type: "cron",
          cron_expression: "0 9 * * 1",
        }),
      ),
    );
  });

  it("fills forward from an old search hit to the latest message without a gap", async () => {
    const all = makeMessages(300);
    state.messages = all.slice(140); // live window: m141..m300
    const target = all[4]!; // m5, far outside the live window
    searchMessagesMock.mockResolvedValue({
      results: [{ ...target, snippet: "早期消息" }],
      has_more: false,
    });
    listOlderMessagesMock.mockImplementation(
      async (_id: string, params: { after_sequence?: number }) => {
        if (params.after_sequence === 4) {
          return { messages: all.slice(4, 204), next_sequence: 300, has_more: true };
        }
        if (params.after_sequence === 204) {
          return { messages: all.slice(204, 300), next_sequence: 300, has_more: false };
        }
        return { messages: [], next_sequence: 300, has_more: false };
      },
    );
    renderRoom();
    await screen.findByTestId("room-message-m141");
    fireEvent.click(screen.getByRole("button", { name: "搜索聊天记录" }));
    fireEvent.click(screen.getByRole("button", { name: "搜索" }));
    const result = await screen.findByTestId("room-search-result-m5");
    fireEvent.click(result);
    await waitFor(() => expect(screen.getByTestId("room-message-m5")).toBeInTheDocument());
    await waitFor(() => expect(screen.getByTestId("room-message-m300")).toBeInTheDocument());
    expect(listOlderMessagesMock).toHaveBeenCalledWith(
      "room-1",
      expect.objectContaining({ after_sequence: 4, limit: 200 }),
    );
    expect(listOlderMessagesMock).toHaveBeenCalledWith(
      "room-1",
      expect.objectContaining({ after_sequence: 204, limit: 200 }),
    );
  });

  it("shows routine limits/missed policy and can clear limits on edit", async () => {
    state.routines = [
      {
        id: "routine-1",
        workspace_id: "ws-1",
        room_id: "room-1",
        name: "日报提醒",
        instruction: "写日报",
        schedule_type: "interval",
        interval_seconds: 300,
        timezone: "UTC",
        target_mode: "route",
        target_agent_ids: [],
        status: "active",
        max_runs: 5,
        max_runs_per_day: 2,
        missed_policy: "catch_up",
        run_count: 1,
        created_by_type: "member",
        created_at: NOW,
        updated_at: NOW,
      },
    ];
    renderRoom();
    await screen.findByText("产品小队");
    openRoomMenu();
    clickMenuItem("群定时任务");
    await screen.findByText("日报提醒");
    expect(screen.getAllByText("每 5 分钟执行一次").length).toBeGreaterThan(0);
    expect(screen.queryByText("300")).not.toBeInTheDocument();
    expect(screen.getByText("最多 5 次")).toBeInTheDocument();
    expect(screen.getByText("每天最多 2 次")).toBeInTheDocument();
    expect(screen.getByText("错过：补跑一次")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /编辑/ }));
    fireEvent.click(screen.getByRole("button", { name: "更多设置" }));
    expect(screen.getByLabelText("总次数上限")).toHaveValue(5);
    fireEvent.change(screen.getByLabelText("总次数上限"), { target: { value: "" } });
    fireEvent.click(screen.getByRole("button", { name: "保存定时任务" }));
    await waitFor(() =>
      expect(mocks.updateRoutine).toHaveBeenCalledWith(
        expect.objectContaining({
          routineId: "routine-1",
          data: expect.objectContaining({ max_runs: null }),
        }),
      ),
    );
  });

  it("shows readable cron schedules and pauses/resumes/deletes routines", async () => {
    state.routines = [
      {
        id: "routine-2",
        workspace_id: "ws-1",
        room_id: "room-1",
        name: "早会提醒",
        instruction: "提醒大家开早会",
        schedule_type: "cron",
        cron_expression: "0 9 * * 1",
        interval_seconds: 0,
        timezone: "Asia/Shanghai",
        target_mode: "route",
        target_agent_ids: [],
        status: "active",
        missed_policy: "skip",
        run_count: 0,
        created_by_type: "member",
        created_at: NOW,
        updated_at: NOW,
      },
    ];
    renderRoom();
    await screen.findByText("产品小队");
    openRoomMenu();
    clickMenuItem("群定时任务");
    const card = await screen.findByTestId("room-routine-routine-2");
    expect(within(card).getByText("每周一 09:00（北京时间）")).toBeInTheDocument();
    fireEvent.click(within(card).getByRole("button", { name: "暂停" }));
    await waitFor(() => expect(mocks.pauseRoutine).toHaveBeenCalledWith("routine-2"));
    fireEvent.click(within(card).getByRole("button", { name: "运行记录" }));
    await waitFor(() => expect(listRoutineRunsMock).toHaveBeenCalledWith("room-1", "routine-2"));
    expect(await within(card).findByText("暂无运行记录")).toBeInTheDocument();
    fireEvent.click(within(card).getByRole("button", { name: "删除" }));
    await waitFor(() => expect(mocks.removeRoutine).toHaveBeenCalledWith("routine-2"));
  });

  it("renders a room_reply lane member reply as lightweight streaming content without task UI", async () => {
    const agentTaskId = "44444444-4444-4444-8444-444444444444";
    listTaskMessages.mockResolvedValue([
      {
        task_id: agentTaskId,
        issue_id: "",
        seq: 1,
        type: "text",
        content: "正在整理方案要点",
      } as TaskMessagePayload,
    ]);
    state.room = makeRoom({
      active_tasks: 1,
      tasks: [
        {
          id: "task-room-reply",
          room_id: "room-1",
          root_task_id: "task-room-reply",
          owner_agent_id: "agent-2",
          agent_task_id: agentTaskId,
          kind: "root",
          lane: "room_reply",
          state: "running",
          instruction: "说说方案",
          requested_by_type: "member",
          assignment_count: 0,
          reply_count: 0,
          created_at: NOW,
          updated_at: NOW,
        },
      ],
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderRoom({}, client);

    expect(await screen.findByText("正在整理方案要点")).toBeInTheDocument();
    const liveReply = document.querySelector(`[data-room-live-reply="${agentTaskId}"]`);
    expect(liveReply).not.toBeNull();
    expect(document.querySelector(`[data-room-live-task="${agentTaskId}"]`)).toBeNull();
    // No task-card status stages or queue hints; only the lightweight typing
    // status plus the streamed reply content.
    expect(screen.queryByText("思考中")).not.toBeInTheDocument();
    expect(screen.queryByText("排队中")).not.toBeInTheDocument();
    expect(screen.queryByText("等待中")).not.toBeInTheDocument();
    expect(screen.queryByText("正在处理上一条，稍后回复…")).not.toBeInTheDocument();
    expect(screen.getByText(/成员乙\s+正在输入\.\.\./)).toBeInTheDocument();

    // Stop capability is still reachable from the composer while streaming.
    const stopButton = screen.getByRole("button", { name: "停止群内任务" });
    fireEvent.click(stopButton);
    await waitFor(() => expect(mocks.stopAll).toHaveBeenCalledTimes(1));

    // Completion persists exactly one formal room message and drops the live row.
    state.messages = [
      {
        id: "reply-room-1",
        room_id: "room-1",
        sequence: 2,
        sender_type: "agent",
        sender_id: "agent-2",
        content: "最终回复：已经完成",
        task_id: agentTaskId,
        message_kind: "message",
        created_at: NOW,
      },
    ];
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["test-messages"] });
    });
    await waitFor(() =>
      expect(document.querySelector(`[data-room-live-reply="${agentTaskId}"]`)).toBeNull(),
    );
    expect(screen.queryByText("正在整理方案要点")).not.toBeInTheDocument();
    expect(screen.getAllByText("最终回复：已经完成")).toHaveLength(1);
  });

  it("keeps room_reply lane replies out of the task dialog and queue-hint UI", async () => {
    listTaskMessages.mockResolvedValue([]);
    state.room = makeRoom({
      active_tasks: 1,
      tasks: [
        {
          id: "task-room-reply-queued",
          room_id: "room-1",
          root_task_id: "task-room-reply-queued",
          owner_agent_id: "agent-2",
          agent_task_id: "55555555-5555-4555-8555-555555555555",
          kind: "root",
          lane: "room_reply",
          state: "queued",
          instruction: "再回答一次",
          requested_by_type: "member",
          assignment_count: 0,
          reply_count: 0,
          wait_reason: "正在处理上一条，稍后回复…",
          created_at: NOW,
          updated_at: NOW,
        },
      ],
    });
    renderRoom();
    await screen.findByText("产品小队");

    expect(screen.getByText(/成员乙\s+正在输入\.\.\./)).toBeInTheDocument();
    expect(screen.queryByText("正在处理上一条，稍后回复…")).not.toBeInTheDocument();
    expect(screen.queryByText("排队中")).not.toBeInTheDocument();
    expect(screen.queryByText("等待中")).not.toBeInTheDocument();
    expect(document.querySelector('[data-room-live-reply="55555555-5555-4555-8555-555555555555"]')).not.toBeNull();
    expect(document.querySelector('[data-room-live-task="55555555-5555-4555-8555-555555555555"]')).toBeNull();

    openRoomMenu();
    expect(screen.queryByRole("menuitem", { name: "正在处理" })).not.toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "全部停止" })).toBeInTheDocument();
  });

  it("renders the shared room reminder strip above the composer for active room wakeups", async () => {
    const fireAt = new Date(Date.now() + 10 * 60_000).toISOString();
    state.wakeups = [
      {
        id: "room-wakeup-1",
        scope: "room",
        chat_session_id: "",
        chat_room_id: "room-1",
        agent_id: "agent-lead",
        title: "喝水",
        instruction: "喝水",
        kind: "at",
        condition: null,
        interval_seconds: null,
        fire_at: fireAt,
        next_eval_at: fireAt,
        expires_at: fireAt,
        status: "active",
        end_reason: null,
        ended_at: null,
        check_count: 0,
        last_check_note: null,
        last_checked_at: null,
        last_task_id: null,
        last_fired_at: null,
        last_error: null,
        source_message_id: null,
        source_task_id: null,
        target_mode: "route",
        target_agent_ids: [],
        created_at: new Date().toISOString(),
        updated_at: new Date().toISOString(),
      },
    ];
    const { container } = renderRoom();
    expect(await screen.findByText(/等待中：喝水/)).toBeInTheDocument();
    const strip = container.querySelector('[data-slot="chat-wakeup-strip"]');
    const composer = container.querySelector('textarea');
    expect(strip).not.toBeNull();
    expect(composer).not.toBeNull();
    expect(
      strip!.compareDocumentPosition(composer!) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
  });
});
