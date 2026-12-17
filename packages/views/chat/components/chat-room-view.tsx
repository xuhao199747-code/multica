"use client";

import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { isImeComposing } from "@multica/core/utils";
import { useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import {
  ArchiveRestore,
  AtSign,
  Brain,
  Check,
  Clock,
  FolderKanban,
  MoreHorizontal,
  Pencil,
  RefreshCw,
  Settings2,
  Square,
  Trash2,
  TriangleAlert,
  Users,
} from "@multica/ui/icons";
import { Button } from "@multica/ui/components/ui/button";
import { IconButton } from "@multica/ui/components/common/icon-button";
import { TooltipHint } from "@multica/ui/components/common/tooltip-hint";
import { Input } from "@multica/ui/components/ui/input";
import { Spinner } from "@multica/ui/components/ui/spinner";
import { Textarea } from "@multica/ui/components/ui/textarea";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@multica/ui/components/ui/dialog";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@multica/ui/components/ui/alert-dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@multica/ui/components/ui/dropdown-menu";
import { cn } from "@multica/ui/lib/utils";
import type {
  Agent,
  ChatRoomApproval,
  ChatRoomMessage,
  Project,
  Squad,
} from "@multica/core/types";
import {
  chatRoomDetailOptions,
  chatRoomMemoriesOptions,
  chatRoomMessagesOptions,
  useChatRoomMemoryMutations,
  useChatRoomMemberMutations,
  useChatRoomTaskControls,
  useDeleteChatRoom,
  useMarkChatRoomRead,
  useSendChatRoomMessage,
  useSetChatRoomArchived,
  useUpdateChatRoom,
} from "@multica/core/chat/rooms";
import { ActorAvatar } from "../../common/actor-avatar";
import { RichContent } from "../../rich-content";
import { ChatRoomAvatar } from "./chat-room-avatar";
import { LiveTaskMessageRow } from "./chat-message-list";
import { BreadcrumbHeader } from "../../layout/breadcrumb-header";
import { useLocale, useT } from "../../i18n";
import { roomSelectClassName } from "./chat-room-create-dialog";
import { SessionRenameInput } from "./session-rename-input";
import { CHAT_COLUMN, CHAT_GUTTER } from "./chat-column";

function timeLabel(iso: string, locale: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleTimeString(locale, { hour: "2-digit", minute: "2-digit" });
}

function toastError(err: unknown, fallback: string) {
  // Backend error strings are untranslated English; keep the localized action
  // label user-facing and leave the raw detail for debugging.
  if (err instanceof Error && err.message.trim()) {
    console.debug("[chat-room]", fallback, err.message);
  }
  toast.error(fallback);
}

function charCount(text: string): number {
  return Array.from(text).length;
}

type ConfirmAction =
  | { kind: "remove-member"; agentId: string; name: string }
  | { kind: "delete-memory"; memoryId: string }
  | { kind: "clear-memories" }
  | { kind: "delete-room" };

type RoomDialog = "none" | "members" | "memories" | "settings" | "project" | "tasks";

export function ChatRoomView({
  wsId,
  roomId,
  agents,
  projects,
  squads = [],
  currentUserName,
  leading,
  onBack,
  onDeleted,
}: {
  wsId: string;
  roomId: string;
  agents: Agent[];
  projects: Project[];
  squads?: Squad[];
  currentUserName?: string;
  /** Far-left header control, mirroring ChatSessionHeader's `leading`. */
  leading?: ReactNode;
  onBack?: () => void;
  onDeleted?: () => void;
}) {
  const { t } = useT("chat");
  const { t: tCommon } = useT("common");
  const locale = useLocale();
  const roomQuery = useQuery(chatRoomDetailOptions(wsId, roomId));
  const messagesQuery = useQuery(chatRoomMessagesOptions(wsId, roomId));
  const memoriesQuery = useQuery(chatRoomMemoriesOptions(wsId, roomId));
  const room = roomQuery.data ?? null;
  const messages = useMemo(
    () => messagesQuery.data?.messages ?? [],
    [messagesQuery.data?.messages],
  );
  const memories = memoriesQuery.data?.memories ?? [];
  const memoryLimit = memoriesQuery.data?.limit ?? 32;
  const memoryMaxChars = memoriesQuery.data?.max_chars ?? 500;
  const squad = squads.find((item) => item.id === room?.squad_id);

  const sendMessage = useSendChatRoomMessage(roomId);
  const updateRoom = useUpdateChatRoom(roomId);
  const deleteRoom = useDeleteChatRoom();
  const memberOps = useChatRoomMemberMutations(roomId);
  const memoryOps = useChatRoomMemoryMutations(roomId);
  const taskControls = useChatRoomTaskControls(roomId);
  const { mutate: markRead } = useMarkChatRoomRead(roomId);
  const setRoomArchived = useSetChatRoomArchived();

  const [draft, setDraft] = useState("");
  const [mentionOpen, setMentionOpen] = useState(false);
  const [mentionIndex, setMentionIndex] = useState(0);
  const [dialog, setDialog] = useState<RoomDialog>("none");
  const [editingTitle, setEditingTitle] = useState(false);
  const [confirmAction, setConfirmAction] = useState<ConfirmAction | null>(null);
  const [newMemory, setNewMemory] = useState("");
  const [editingMemoryId, setEditingMemoryId] = useState<string | null>(null);
  const [editingMemoryText, setEditingMemoryText] = useState("");
  const [settingsTitle, setSettingsTitle] = useState("");
  const [settingsInstructions, setSettingsInstructions] = useState("");
  const [settingsProjectId, setSettingsProjectId] = useState("");
  const [addAgentId, setAddAgentId] = useState("");
  const listRef = useRef<HTMLDivElement>(null);
  const contentRef = useRef<HTMLDivElement>(null);
  const composerRef = useRef<HTMLDivElement>(null);
  const stickToBottomRef = useRef(true);
  const forceScrollRef = useRef(false);
  const lastMarkedSequenceRef = useRef(0);
  const roomArchived = room?.status === "archived";

  useEffect(() => {
    if (!roomArchived) return;
    setMentionOpen(false);
    setEditingTitle(false);
    setEditingMemoryId(null);
    setNewMemory("");
  }, [roomArchived]);

  useEffect(() => {
    if (!room) return;
    setSettingsTitle(room.title);
    setSettingsInstructions(room.instructions ?? "");
    setSettingsProjectId(room.project_id ?? "");
    // eslint-disable-next-line react-hooks/exhaustive-deps -- only reset when the room identity/fields change
  }, [room?.id, room?.title, room?.instructions, room?.project_id]);

  useEffect(() => {
    lastMarkedSequenceRef.current = 0;
    stickToBottomRef.current = true;
    setDialog("none");
    setEditingTitle(false);
    setConfirmAction(null);
  }, [roomId]);

  useEffect(() => {
    const el = listRef.current;
    if (!el) return;
    if (forceScrollRef.current || stickToBottomRef.current) {
      el.scrollTop = el.scrollHeight;
    }
    forceScrollRef.current = false;
  }, [messages.length]);

  // Live task timelines grow without changing messages.length; follow their
  // content growth only while the reader is still at the live end.
  useEffect(() => {
    const el = listRef.current;
    const content = contentRef.current;
    if (!el || !content || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => {
      if (forceScrollRef.current || stickToBottomRef.current) {
        forceScrollRef.current = false;
        el.scrollTop = el.scrollHeight;
      }
    });
    observer.observe(content);
    return () => observer.disconnect();
  }, [roomId]);

  useEffect(() => {
    if (!room) return;
    const sequence = messagesQuery.data?.next_sequence ?? room.next_sequence;
    if (sequence <= 0) return;
    if (lastMarkedSequenceRef.current >= sequence) return;
    lastMarkedSequenceRef.current = sequence;
    markRead(sequence);
  }, [room, messagesQuery.data?.next_sequence, markRead]);

  useEffect(() => {
    if (!mentionOpen) return;
    const onPointerDown = (e: MouseEvent | TouchEvent) => {
      if (composerRef.current && !composerRef.current.contains(e.target as Node)) {
        setMentionOpen(false);
      }
    };
    document.addEventListener("mousedown", onPointerDown);
    return () => document.removeEventListener("mousedown", onPointerDown);
  }, [mentionOpen]);

  const agentById = useMemo(() => new Map(agents.map((a) => [a.id, a])), [agents]);
  const memberName = (id?: string) => {
    if (!id) return "";
    const m = room?.members?.find((x) => x.agent_id === id);
    return m?.name ?? agentById.get(id)?.name ?? id.slice(0, 8);
  };
  const memberById = useMemo(
    () => new Map((room?.members ?? []).map((m) => [m.agent_id, m])),
    [room?.members],
  );
  const approvalById = useMemo(() => {
    const map = new Map<string, ChatRoomApproval>();
    for (const a of room?.approvals ?? []) map.set(a.id, a);
    return map;
  }, [room?.approvals]);
  const activeTasks = useMemo(
    () => (room?.tasks ?? []).filter((t) => ["queued", "running", "paused"].includes(t.state)),
    [room?.tasks],
  );
  const persistedMessageIds = useMemo(
    () => new Set(messages.map((m) => m.id)),
    [messages],
  );
  const persistedTaskIds = useMemo(() => {
    const set = new Set<string>();
    for (const m of messages) {
      if (m.task_id) set.add(m.task_id);
    }
    return set;
  }, [messages]);
  // Room tasks that are in flight and have not yet written their final room
  // message. Once the persisted reply (task_id = agent task id) lands, the
  // live row disappears so the same answer is never shown twice.
  const liveTasks = useMemo(
    () =>
      activeTasks
        .filter(
          (task) =>
            (task.state === "queued" || task.state === "running") &&
            !(task.agent_task_id && persistedTaskIds.has(task.agent_task_id)) &&
            !(task.result_message_id && persistedMessageIds.has(task.result_message_id)),
        )
        .sort((a, b) => Date.parse(a.created_at) - Date.parse(b.created_at)),
    [activeTasks, persistedTaskIds, persistedMessageIds],
  );
  const availableToAdd = agents.filter(
    (a) => !a.archived_at && !memberById.has(a.id),
  );
  const linkedProject = projects.find((p) => p.id === room?.project_id);

  const mentionOptions = useMemo(
    () => [
      { name: "all", label: t(($) => $.room.composer.mention_all), isLeader: false },
      ...(room?.members ?? []).map((m) => ({
        name: m.name ?? "",
        label: m.name ?? m.agent_id.slice(0, 8),
        isLeader: m.role === "leader",
      })),
    ],
    [room?.members, t],
  );

  const insertMention = (name: string) => {
    setDraft((d) => {
      const base = d.endsWith("@") ? d.slice(0, -1) : d;
      const needsSpace = base.length > 0 && !/\s$/.test(base);
      return `${base}${needsSpace ? " " : ""}@${name} `;
    });
    setMentionOpen(false);
    setMentionIndex(0);
  };

  const handleSend = async () => {
    if (roomArchived) return;
    const content = draft.trim();
    if (!content) return;
    forceScrollRef.current = true;
    setDraft("");
    setMentionOpen(false);
    setMentionIndex(0);
    try {
      await sendMessage.mutateAsync(content);
    } catch (err) {
      toastError(err, t(($) => $.room.messages.send_failed));
      setDraft(content);
    }
  };

  const handleRenameTitle = async (value: string) => {
    if (roomArchived) return;
    setEditingTitle(false);
    const title = value.trim();
    if (!title || title === room?.title) return;
    try {
      await updateRoom.mutateAsync({ title });
      toast.success(t(($) => $.room.list.rename_success));
    } catch (err) {
      toastError(err, t(($) => $.room.list.rename_failed));
    }
  };

  const handleSaveSettings = async () => {
    if (roomArchived) return;
    if (!settingsTitle.trim()) {
      toast.error(t(($) => $.room.settings.title_required));
      return;
    }
    try {
      await updateRoom.mutateAsync({
        title: settingsTitle.trim(),
        instructions: settingsInstructions,
      });
      toast.success(t(($) => $.room.settings.save_success));
      setDialog("none");
    } catch (err) {
      toastError(err, t(($) => $.room.settings.save_failed));
    }
  };

  const handleSaveProject = async () => {
    if (roomArchived) return;
    try {
      await updateRoom.mutateAsync({
        project_id: settingsProjectId || null,
        clear_project: !settingsProjectId,
      });
      toast.success(t(($) => $.room.settings.save_success));
      setDialog("none");
    } catch (err) {
      toastError(err, t(($) => $.room.settings.save_failed));
    }
  };

  const handleStopAll = async () => {
    if (roomArchived) return;
    try {
      const res = await taskControls.stopAll.mutateAsync();
      toast.success(t(($) => $.room.view.stop_all_success, { count: res.stopped }));
    } catch (err) {
      toastError(err, t(($) => $.room.view.stop_all_failed));
    }
  };

  const handleStopTask = async (taskId: string) => {
    if (roomArchived) return;
    try {
      await taskControls.stop.mutateAsync(taskId);
    } catch (err) {
      toastError(err, t(($) => $.room.tasks.stop_failed));
    }
  };

  const handleReassignTask = async (taskId: string, agentId: string) => {
    if (roomArchived) return;
    try {
      await taskControls.reassign.mutateAsync({ taskId, agentId });
      toast.success(
        t(($) => $.room.tasks.reassign_success, {
          name: memberName(agentId),
        }),
      );
    } catch (err) {
      toastError(err, t(($) => $.room.tasks.reassign_failed));
    }
  };

  const handleAddMemory = async () => {
    if (roomArchived) return;
    const text = newMemory.trim();
    if (!text) return;
    if (charCount(text) > memoryMaxChars) {
      toast.error(t(($) => $.room.memories.too_long, { max: memoryMaxChars }));
      return;
    }
    if (memories.length >= memoryLimit) {
      toast.error(t(($) => $.room.memories.limit_reached, { limit: memoryLimit }));
      return;
    }
    try {
      await memoryOps.create.mutateAsync(text);
      setNewMemory("");
    } catch (err) {
      toastError(err, t(($) => $.room.memories.create_failed));
    }
  };

  const handleSaveMemory = async (memoryId: string) => {
    if (roomArchived) return;
    const text = editingMemoryText.trim();
    if (!text) return;
    if (charCount(text) > memoryMaxChars) {
      toast.error(t(($) => $.room.memories.too_long, { max: memoryMaxChars }));
      return;
    }
    try {
      await memoryOps.update.mutateAsync({ id: memoryId, text });
      setEditingMemoryId(null);
    } catch (err) {
      toastError(err, t(($) => $.room.memories.save_failed));
    }
  };

  const runConfirmAction = async () => {
    const action = confirmAction;
    setConfirmAction(null);
    if (!action) return;
    if (action.kind === "remove-member") {
      if (roomArchived) return;
      try {
        await memberOps.remove.mutateAsync(action.agentId);
      } catch (err) {
        toastError(err, t(($) => $.room.members.remove_failed));
      }
      return;
    }
    if (action.kind === "delete-memory") {
      if (roomArchived) return;
      try {
        await memoryOps.remove.mutateAsync(action.memoryId);
      } catch (err) {
        toastError(err, t(($) => $.room.memories.delete_failed));
      }
      return;
    }
    if (action.kind === "clear-memories") {
      if (roomArchived) return;
      try {
        await memoryOps.clear.mutateAsync();
        toast.success(t(($) => $.room.memories.clear_success));
      } catch (err) {
        toastError(err, t(($) => $.room.memories.clear_failed));
      }
      return;
    }
    if (action.kind === "delete-room") {
      try {
        await deleteRoom.mutateAsync(roomId);
        onDeleted?.();
      } catch (err) {
        toastError(err, t(($) => $.room.settings.delete_failed));
      }
    }
  };

  if (!room) {
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-3 px-4 text-center text-body text-muted-foreground">
        {roomQuery.isLoading ? (
          <>
            <Spinner className="size-5" />
            <span>{t(($) => $.room.view.loading)}</span>
          </>
        ) : (
          <>
            <span>{t(($) => $.room.view.not_found)}</span>
            {onBack && (
              <Button variant="outline" size="sm" onClick={onBack}>
                {t(($) => $.room.view.back_to_list)}
              </Button>
            )}
          </>
        )}
      </div>
    );
  }

  const newMemoryChars = charCount(newMemory.trim());
  const editingMemoryChars = charCount(editingMemoryText.trim());
  const confirmCopy =
    confirmAction?.kind === "remove-member"
      ? {
          title: t(($) => $.room.members.remove_title),
          description: t(($) => $.room.members.remove_description, {
            name: confirmAction.name,
          }),
          action: t(($) => $.room.members.confirm),
          cancel: t(($) => $.room.members.cancel),
        }
      : confirmAction?.kind === "delete-memory"
        ? {
            title: t(($) => $.room.memories.delete_title),
            description: t(($) => $.room.memories.delete_description),
            action: t(($) => $.room.memories.confirm),
            cancel: t(($) => $.room.memories.cancel),
          }
        : confirmAction?.kind === "clear-memories"
          ? {
              title: t(($) => $.room.memories.clear_title),
              description: t(($) => $.room.memories.clear_description),
              action: t(($) => $.room.memories.clear),
              cancel: t(($) => $.room.memories.cancel),
            }
          : confirmAction?.kind === "delete-room"
            ? {
                title: t(($) => $.room.settings.delete_title),
                description: t(($) => $.room.settings.delete_description, {
                  title: room.title,
                }),
                action: t(($) => $.room.settings.delete),
                cancel: t(($) => $.room.settings.cancel),
              }
            : null;

  const headerTitle = roomArchived ? (
    <div className="flex min-w-0 items-center gap-1.5">
      <span className="min-w-0 truncate text-body font-medium text-foreground">
        {room.title}
      </span>
      <span
        data-room-archived=""
        className="shrink-0 rounded-sm bg-muted px-1.5 py-0.5 text-micro font-medium text-muted-foreground"
      >
        {t(($) => $.list.archived_title)}
      </span>
    </div>
  ) : editingTitle ? (
    <div className="min-w-0 max-w-96 flex-1">
      <SessionRenameInput
        initialValue={room.title}
        ariaLabel={t(($) => $.room.header.rename)}
        onSubmit={(value) => void handleRenameTitle(value)}
        onCancel={() => setEditingTitle(false)}
      />
    </div>
  ) : (
    <TooltipHint label={t(($) => $.room.header.rename)}>
      <button
        type="button"
        onClick={() => setEditingTitle(true)}
        className="min-w-0 truncate text-left text-body font-medium text-foreground outline-none hover:text-foreground/80 focus-visible:text-foreground/80"
      >
        {room.title}
      </button>
    </TooltipHint>
  );

  return (
    <div className="flex min-h-0 flex-1 flex-col @container">
      <BreadcrumbHeader
        leading={leading ?? false}
        segments={[]}
        leaf={
          <div className="flex min-w-0 items-center gap-1.5">
            <ChatRoomAvatar room={room} squad={squad} size="sm" />
            {headerTitle}
          </div>
        }
        actions={
          <DropdownMenu>
            <DropdownMenuTrigger
              render={
                <IconButton
                  label={tCommon(($) => $.more_actions)}
                  tooltipSide="bottom"
                  className="text-muted-foreground"
                />
              }
            >
              <MoreHorizontal className="h-4 w-4" />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-auto">
              {roomArchived ? (
                <>
                  <DropdownMenuItem
                    onClick={() => setRoomArchived.mutate({ roomId, archived: false })}
                  >
                    <ArchiveRestore className="h-4 w-4" />
                    {t(($) => $.list.unarchive)}
                  </DropdownMenuItem>
                  <DropdownMenuSeparator />
                </>
              ) : (
                <>
                  <DropdownMenuItem onClick={() => setEditingTitle(true)}>
                    <Pencil className="h-4 w-4" />
                    {t(($) => $.room.header.rename)}
                  </DropdownMenuItem>
                  <DropdownMenuSeparator />
                </>
              )}
              <DropdownMenuItem onClick={() => setDialog("members")}>
                <Users className="h-4 w-4" />
                {t(($) => $.room.menu.members)}
              </DropdownMenuItem>
              <DropdownMenuItem onClick={() => setDialog("memories")}>
                <Brain className="h-4 w-4" />
                {t(($) => $.room.menu.memories)}
              </DropdownMenuItem>
              {!roomArchived && (
                <>
                  <DropdownMenuItem onClick={() => setDialog("settings")}>
                    <Settings2 className="h-4 w-4" />
                    {t(($) => $.room.menu.settings)}
                  </DropdownMenuItem>
                  <DropdownMenuItem onClick={() => setDialog("project")}>
                    <FolderKanban className="h-4 w-4" />
                    {t(($) => $.room.menu.project)}
                  </DropdownMenuItem>
                  {activeTasks.length > 0 && (
                    <>
                      <DropdownMenuSeparator />
                      <DropdownMenuItem onClick={() => setDialog("tasks")}>
                        <Clock className="h-4 w-4" />
                        {t(($) => $.room.tasks.heading)}
                      </DropdownMenuItem>
                      <DropdownMenuItem
                        disabled={taskControls.stopAll.isPending}
                        onClick={() => void handleStopAll()}
                      >
                        <Square className="h-4 w-4" />
                        {t(($) => $.room.menu.stop_all)}
                      </DropdownMenuItem>
                    </>
                  )}
                </>
              )}
              <DropdownMenuSeparator />
              <DropdownMenuItem
                variant="destructive"
                onClick={() => setConfirmAction({ kind: "delete-room" })}
              >
                <Trash2 className="h-4 w-4" />
                {t(($) => $.room.menu.delete)}
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        }
      />

      <div
        ref={listRef}
        onScroll={handleMessageListScroll}
        className={cn("min-h-0 flex-1 overflow-y-auto", CHAT_GUTTER)}
      >
        <div ref={contentRef} className={cn(CHAT_COLUMN, "space-y-4 py-4")}>
          {messages.length === 0 && liveTasks.length === 0 && (
            <p className="mx-auto max-w-md py-10 text-center text-body text-muted-foreground">
              {t(($) => $.room.messages.empty)}
            </p>
          )}
          {messages.map((m) => (
            <RoomMessageRow
              key={m.id}
              message={m}
              room={room}
              memberName={memberName}
              currentUserName={currentUserName}
              locale={locale}
              approval={
                m.metadata?.approval_id
                  ? approvalById.get(String(m.metadata.approval_id))
                  : undefined
              }
              approving={roomArchived || taskControls.approve.isPending}
              rejecting={roomArchived || taskControls.reject.isPending}
              onApprove={async (id) => {
                if (roomArchived) return;
                try {
                  await taskControls.approve.mutateAsync(id);
                } catch (err) {
                  toastError(err, t(($) => $.room.approvals.approve_failed));
                }
              }}
              onReject={async (id) => {
                if (roomArchived) return;
                try {
                  await taskControls.reject.mutateAsync(id);
                } catch (err) {
                  toastError(err, t(($) => $.room.approvals.reject_failed));
                }
              }}
            />
          ))}
          {liveTasks.map((task) => (
            <LiveTaskMessageRow
              key={`live:${task.id}`}
              taskId={task.agent_task_id}
              createdAt={task.created_at}
              status={task.state}
              agentId={task.owner_agent_id}
              agentName={memberName(task.owner_agent_id)}
              isLeader={task.owner_agent_id === room.lead_agent_id}
              timeLabel={timeLabel(task.created_at, locale)}
            />
          ))}
        </div>
      </div>

      <div className={cn(CHAT_GUTTER, "relative z-10 pb-3 pt-0")}>
        <div className={CHAT_COLUMN}>
          <div
            ref={composerRef}
            className="relative"
            onKeyDown={(e) => {
              if (e.key === "Escape" && mentionOpen) {
                e.stopPropagation();
                setMentionOpen(false);
              }
            }}
          >
            {mentionOpen && !roomArchived && (
              <div
                role="listbox"
                aria-label={t(($) => $.room.composer.mention_aria)}
                className="absolute bottom-full left-0 z-10 mb-1 w-60 overflow-hidden rounded-lg border border-surface-border bg-popover p-1 shadow-menu"
              >
                {mentionOptions.map((option, index) => (
                  <button
                    type="button"
                    role="option"
                    aria-selected={index === mentionIndex}
                    key={`${option.name}-${index}`}
                    className={cn(
                      "flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-body transition-colors hover:bg-accent",
                      index === mentionIndex && "bg-accent",
                    )}
                    onMouseEnter={() => setMentionIndex(index)}
                    onClick={() => insertMention(option.name)}
                  >
                    <AtSign className="size-3.5 shrink-0 text-muted-foreground" aria-hidden="true" />
                    <span className="min-w-0 flex-1 truncate">{option.label}</span>
                    {option.isLeader && (
                      <span className="ml-auto shrink-0 text-micro text-muted-foreground">
                        {t(($) => $.room.composer.leader)}
                      </span>
                    )}
                  </button>
                ))}
              </div>
            )}
            <div className="rounded-lg border border-surface-border bg-surface transition-[border-color,box-shadow] focus-within:border-brand focus-within:ring-2 focus-within:ring-ring/20">
              <textarea
                aria-label={t(($) => $.room.composer.input_aria)}
                disabled={roomArchived}
                className="min-h-16 w-full resize-none bg-transparent px-3 py-2 text-body outline-none placeholder:text-muted-foreground disabled:cursor-not-allowed disabled:opacity-60"
                placeholder={
                  roomArchived
                    ? t(($) => $.input.placeholder_archived)
                    : t(($) => $.room.composer.placeholder)
                }
                value={draft}
                onChange={(e) => {
                  if (roomArchived) return;
                  const next = e.target.value;
                  setDraft(next);
                  if (next.endsWith("@")) {
                    setMentionOpen(true);
                    setMentionIndex(0);
                  } else if (mentionOpen && !next.includes("@")) {
                    setMentionOpen(false);
                  }
                }}
                onKeyDown={(e) => {
                  if (roomArchived || isImeComposing(e)) return;
                  if (mentionOpen && (e.key === "ArrowDown" || e.key === "ArrowUp")) {
                    e.preventDefault();
                    setMentionIndex((index) =>
                      mentionOptions.length === 0
                        ? 0
                        : (index + (e.key === "ArrowDown" ? 1 : -1) + mentionOptions.length) %
                          mentionOptions.length,
                    );
                    return;
                  }
                  if (mentionOpen && e.key === "Enter" && !e.shiftKey) {
                    e.preventDefault();
                    const option = mentionOptions[mentionIndex] ?? mentionOptions[0];
                    if (option) insertMention(option.name);
                    return;
                  }
                  if (e.key === "Enter" && !e.shiftKey) {
                    e.preventDefault();
                    void handleSend();
                  }
                }}
              />
              <div className="flex items-center justify-between gap-2 px-2 pb-2">
                <Button
                  variant="ghost"
                  size="sm"
                  aria-expanded={mentionOpen}
                  disabled={roomArchived}
                  onClick={() => {
                    if (roomArchived) return;
                    setMentionOpen((v) => !v);
                    setMentionIndex(0);
                  }}
                >
                  <AtSign className="size-3.5" />
                  {t(($) => $.room.composer.mention_button)}
                </Button>
                <Button
                  size="sm"
                  disabled={roomArchived || !draft.trim() || sendMessage.isPending}
                  onClick={() => void handleSend()}
                >
                  {t(($) => $.room.composer.send)}
                </Button>
              </div>
            </div>
          </div>
        </div>
      </div>

      <Dialog
        open={dialog === "members"}
        onOpenChange={(open) => {
          if (!open) setDialog("none");
        }}
      >
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>{t(($) => $.room.menu.members)}</DialogTitle>
            <DialogDescription>{t(($) => $.room.members.sync_hint)}</DialogDescription>
          </DialogHeader>
          <div className="max-h-[55vh] space-y-2 overflow-y-auto pr-1">
            {(room.members ?? []).map((m) => (
              <div
                key={m.agent_id}
                className="flex items-center justify-between gap-2 rounded-lg border border-surface-border bg-surface-raised px-2.5 py-2"
              >
                <div className="flex min-w-0 items-center gap-2">
                  <ActorAvatar
                    actorType="agent"
                    actorId={m.agent_id}
                    name={m.name}
                    size="sm"
                    profileLink={false}
                  />
                  <span className="truncate font-medium">
                    {m.name ?? m.agent_id.slice(0, 8)}
                  </span>
                  <span className="rounded-sm bg-muted px-1.5 py-0.5 text-micro text-muted-foreground">
                    {m.role === "leader"
                      ? t(($) => $.room.members.leader)
                      : t(($) => $.room.members.member)}
                  </span>
                  {m.archived && (
                    <span className="rounded-sm bg-muted px-1.5 py-0.5 text-micro text-muted-foreground">
                      {t(($) => $.room.members.archived)}
                    </span>
                  )}
                </div>
                {m.role !== "leader" && (
                  <Button
                    variant="ghost"
                    size="sm"
                    className="text-muted-foreground hover:text-destructive"
                    disabled={roomArchived || memberOps.remove.isPending}
                    onClick={() =>
                      roomArchived
                        ? undefined
                        : setConfirmAction({
                            kind: "remove-member",
                            agentId: m.agent_id,
                            name: m.name ?? m.agent_id.slice(0, 8),
                          })
                    }
                  >
                    <Trash2 className="size-3.5" />
                    {t(($) => $.room.members.remove)}
                  </Button>
                )}
              </div>
            ))}
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <select
              aria-label={t(($) => $.room.members.add_aria)}
              className={cn(roomSelectClassName, "w-auto min-w-40 flex-1 sm:flex-none")}
              value={addAgentId}
              disabled={roomArchived || availableToAdd.length === 0 || memberOps.add.isPending}
              onChange={(e) => setAddAgentId(e.target.value)}
            >
              <option value="">
                {availableToAdd.length === 0
                  ? t(($) => $.room.members.add_none)
                  : t(($) => $.room.members.add_placeholder)}
              </option>
              {availableToAdd.map((a) => (
                <option key={a.id} value={a.id}>
                  {a.name}
                </option>
              ))}
            </select>
            <Button
              size="sm"
              disabled={roomArchived || !addAgentId || memberOps.add.isPending}
              onClick={async () => {
                if (roomArchived) return;
                try {
                  await memberOps.add.mutateAsync(addAgentId);
                  setAddAgentId("");
                  toast.success(t(($) => $.room.members.add_success));
                } catch (err) {
                  toastError(err, t(($) => $.room.members.add_failed));
                }
              }}
            >
              {t(($) => $.room.members.add_action)}
            </Button>
            <Button
              variant="outline"
              size="sm"
              disabled={roomArchived || !room.squad_id || memberOps.sync.isPending}
              onClick={async () => {
                if (roomArchived) return;
                try {
                  await memberOps.sync.mutateAsync();
                  toast.success(t(($) => $.room.members.sync_success));
                } catch (err) {
                  toastError(err, t(($) => $.room.members.sync_failed));
                }
              }}
            >
              <RefreshCw
                className={cn(
                  "size-3.5",
                  memberOps.sync.isPending && "animate-spin motion-reduce:animate-none",
                )}
              />
              {t(($) => $.room.members.sync)}
            </Button>
          </div>
        </DialogContent>
      </Dialog>

      <Dialog
        open={dialog === "memories"}
        onOpenChange={(open) => {
          if (!open) setDialog("none");
        }}
      >
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>{t(($) => $.room.menu.memories)}</DialogTitle>
            <DialogDescription>
              {t(($) => $.room.memories.count, {
                count: memories.length,
                limit: memoryLimit,
                max: memoryMaxChars,
              })}
            </DialogDescription>
          </DialogHeader>
          <div className="flex flex-wrap gap-2">
            <Input
              aria-label={t(($) => $.room.memories.add_aria)}
              className="min-w-40 flex-1"
              placeholder={t(($) => $.room.memories.add_placeholder, {
                max: memoryMaxChars,
              })}
              maxLength={memoryMaxChars}
              value={newMemory}
              disabled={roomArchived}
              onChange={(e) => setNewMemory(e.target.value)}
              onKeyDown={(e) => {
                if (roomArchived) return;
                if (e.key === "Enter" && !isImeComposing(e)) {
                  e.preventDefault();
                  void handleAddMemory();
                }
              }}
            />
            <Button
              size="sm"
              disabled={
                roomArchived ||
                !newMemory.trim() ||
                newMemoryChars > memoryMaxChars ||
                memories.length >= memoryLimit ||
                memoryOps.create.isPending
              }
              onClick={() => void handleAddMemory()}
            >
              {t(($) => $.room.memories.add_action)}
            </Button>
            <Button
              variant="outline"
              size="sm"
              disabled={roomArchived || memories.length === 0 || memoryOps.clear.isPending}
              onClick={() =>
                roomArchived ? undefined : setConfirmAction({ kind: "clear-memories" })
              }
            >
              {t(($) => $.room.memories.clear)}
            </Button>
          </div>
          {newMemoryChars > memoryMaxChars && (
            <p className="text-micro text-destructive">
              {t(($) => $.room.memories.over_by, {
                count: newMemoryChars - memoryMaxChars,
              })}
            </p>
          )}
          <div className="max-h-[50vh] space-y-2 overflow-y-auto pr-1">
            {memories.length === 0 && (
              <p className="text-caption text-muted-foreground">
                {t(($) => $.room.memories.empty)}
              </p>
            )}
            {memories.map((m) => (
              <div
                key={m.id}
                className="rounded-lg border border-surface-border bg-surface-raised px-2.5 py-2"
              >
                {editingMemoryId === m.id ? (
                  <div className="space-y-1.5">
                    <div className="flex flex-wrap gap-2">
                      <Input
                        aria-label={t(($) => $.room.memories.edit_aria)}
                        className="min-w-40 flex-1"
                        maxLength={memoryMaxChars}
                        value={editingMemoryText}
                        onChange={(e) => setEditingMemoryText(e.target.value)}
                        onKeyDown={(e) => {
                          if (isImeComposing(e)) return;
                          if (e.key === "Enter") {
                            e.preventDefault();
                            void handleSaveMemory(m.id);
                          }
                          if (e.key === "Escape") setEditingMemoryId(null);
                        }}
                      />
                      <Button
                        size="sm"
                        disabled={
                          roomArchived ||
                          !editingMemoryText.trim() ||
                          editingMemoryChars > memoryMaxChars ||
                          memoryOps.update.isPending
                        }
                        onClick={() => void handleSaveMemory(m.id)}
                      >
                        {t(($) => $.room.memories.save)}
                      </Button>
                      <Button
                        variant="ghost"
                        size="sm"
                        onClick={() => setEditingMemoryId(null)}
                      >
                        {t(($) => $.room.memories.cancel)}
                      </Button>
                    </div>
                    {editingMemoryChars > memoryMaxChars && (
                      <p className="text-micro text-destructive">
                        {t(($) => $.room.memories.over_by, {
                          count: editingMemoryChars - memoryMaxChars,
                        })}
                      </p>
                    )}
                  </div>
                ) : (
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0">
                      <p className="whitespace-pre-wrap break-words text-body">{m.text}</p>
                      <span className="text-micro text-muted-foreground">
                        {m.origin === "manual" || m.protected
                          ? t(($) => $.room.memories.origin_manual)
                          : t(($) => $.room.memories.origin_auto)}
                      </span>
                    </div>
                    <div className="flex shrink-0 gap-1">
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        aria-label={t(($) => $.room.memories.edit_action_aria)}
                        disabled={roomArchived}
                        onClick={() => {
                          if (roomArchived) return;
                          setEditingMemoryId(m.id);
                          setEditingMemoryText(m.text);
                        }}
                      >
                        <Pencil className="size-3.5" />
                      </Button>
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        aria-label={t(($) => $.room.memories.delete_action_aria)}
                        disabled={roomArchived || memoryOps.remove.isPending}
                        onClick={() =>
                          roomArchived
                            ? undefined
                            : setConfirmAction({ kind: "delete-memory", memoryId: m.id })
                        }
                      >
                        <Trash2 className="size-3.5" />
                      </Button>
                    </div>
                  </div>
                )}
              </div>
            ))}
          </div>
        </DialogContent>
      </Dialog>

      <Dialog
        open={dialog === "settings" && !roomArchived}
        onOpenChange={(open) => {
          if (!open) setDialog("none");
        }}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{t(($) => $.room.menu.settings)}</DialogTitle>
            <DialogDescription className="sr-only">
              {t(($) => $.room.menu.settings)}
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-3">
            <div className="space-y-1.5">
              <label
                htmlFor="chat-room-settings-title"
                className="block text-caption font-medium"
              >
                {t(($) => $.room.settings.title_label)}
              </label>
              <Input
                id="chat-room-settings-title"
                aria-label={t(($) => $.room.settings.title_aria)}
                value={settingsTitle}
                onChange={(e) => setSettingsTitle(e.target.value)}
              />
            </div>
            <div className="space-y-1.5">
              <label
                htmlFor="chat-room-settings-instructions"
                className="block text-caption font-medium"
              >
                {t(($) => $.room.settings.instructions_label)}
              </label>
              <Textarea
                id="chat-room-settings-instructions"
                aria-label={t(($) => $.room.settings.instructions_aria)}
                className="min-h-20"
                value={settingsInstructions}
                onChange={(e) => setSettingsInstructions(e.target.value)}
              />
            </div>
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setDialog("none")}>
              {t(($) => $.room.settings.cancel)}
            </Button>
            <Button
              disabled={!settingsTitle.trim() || updateRoom.isPending}
              onClick={() => void handleSaveSettings()}
            >
              {t(($) => $.room.settings.save)}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog
        open={dialog === "project" && !roomArchived}
        onOpenChange={(open) => {
          if (!open) setDialog("none");
        }}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{t(($) => $.room.menu.project)}</DialogTitle>
            <DialogDescription className="sr-only">
              {t(($) => $.room.settings.project_label)}
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-2">
            <label
              htmlFor="chat-room-settings-project"
              className="block text-caption font-medium"
            >
              {t(($) => $.room.settings.project_label)}
            </label>
            <select
              id="chat-room-settings-project"
              aria-label={t(($) => $.room.settings.project_aria)}
              className={roomSelectClassName}
              value={settingsProjectId}
              onChange={(e) => setSettingsProjectId(e.target.value)}
            >
              <option value="">{t(($) => $.room.settings.project_none)}</option>
              {projects.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.title}
                </option>
              ))}
            </select>
            {linkedProject && (
              <p className="text-caption text-muted-foreground">{linkedProject.title}</p>
            )}
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setDialog("none")}>
              {t(($) => $.room.settings.cancel)}
            </Button>
            <Button
              disabled={updateRoom.isPending}
              onClick={() => void handleSaveProject()}
            >
              {t(($) => $.room.settings.save)}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog
        open={dialog === "tasks" && !roomArchived}
        onOpenChange={(open) => {
          if (!open) setDialog("none");
        }}
      >
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>{t(($) => $.room.tasks.heading)}</DialogTitle>
            <DialogDescription className="sr-only">
              {t(($) => $.room.tasks.heading)}
            </DialogDescription>
          </DialogHeader>
          <div className="max-h-[55vh] space-y-2 overflow-y-auto pr-1">
            {activeTasks.map((task) => {
              const isPaused = task.state === "paused";
              const stateLabel = isPaused
                ? t(($) => $.room.tasks.paused)
                : task.state === "queued"
                  ? t(($) => $.room.tasks.queued)
                  : t(($) => $.room.tasks.running);
              const targets = (room.members ?? []).filter(
                (m) => m.agent_id !== task.owner_agent_id,
              );
              return (
                <div
                  key={task.id}
                  className="space-y-2 rounded-lg border border-surface-border bg-surface-raised px-2.5 py-2"
                >
                  <div className="flex min-w-0 items-center gap-2">
                    <ActorAvatar
                      actorType="agent"
                      actorId={task.owner_agent_id}
                      name={memberName(task.owner_agent_id)}
                      size="sm"
                      profileLink={false}
                    />
                    <span className="min-w-0 truncate text-body font-medium">
                      {memberName(task.owner_agent_id)}
                    </span>
                    <span className="ml-auto shrink-0 text-micro text-muted-foreground">
                      {stateLabel}
                    </span>
                  </div>
                  {task.instruction ? (
                    <p className="whitespace-pre-wrap break-words text-caption text-muted-foreground">
                      {task.instruction}
                    </p>
                  ) : null}
                  {task.wait_reason ? (
                    <p className="text-micro text-muted-foreground">{task.wait_reason}</p>
                  ) : null}
                  <div className="flex flex-wrap items-center gap-2">
                    <Button
                      variant="outline"
                      size="sm"
                      disabled={roomArchived || taskControls.stop.isPending}
                      onClick={() => void handleStopTask(task.id)}
                    >
                      <Square className="size-3" aria-hidden="true" />
                      {t(($) => $.room.tasks.stop)}
                    </Button>
                    {!isPaused && targets.length > 0 && (
                      <select
                        aria-label={t(($) => $.room.tasks.more_aria)}
                        className={cn(roomSelectClassName, "w-auto min-w-36 flex-1")}
                        defaultValue=""
                        disabled={roomArchived || taskControls.reassign.isPending}
                        onChange={(e) => {
                          if (roomArchived) return;
                          const agentId = e.target.value;
                          e.currentTarget.value = "";
                          if (agentId) void handleReassignTask(task.id, agentId);
                        }}
                      >
                        <option value="">{t(($) => $.room.tasks.more_aria)}</option>
                        {targets.map((m) => (
                          <option key={m.agent_id} value={m.agent_id}>
                            {t(($) => $.room.tasks.reassign_to, {
                              name: m.name ?? m.agent_id.slice(0, 8),
                            })}
                          </option>
                        ))}
                      </select>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setDialog("none")}>
              {t(($) => $.room.settings.cancel)}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <AlertDialog
        open={!!confirmAction}
        onOpenChange={(open) => {
          if (!open) setConfirmAction(null);
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{confirmCopy?.title}</AlertDialogTitle>
            <AlertDialogDescription>{confirmCopy?.description}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{confirmCopy?.cancel}</AlertDialogCancel>
            <AlertDialogAction variant="destructive" onClick={() => void runConfirmAction()}>
              {confirmCopy?.action}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );

  function handleMessageListScroll() {
    const el = listRef.current;
    if (!el) return;
    stickToBottomRef.current = el.scrollHeight - el.scrollTop - el.clientHeight <= 80;
  }
}

function RoomMessageRow({
  message,
  room,
  memberName,
  currentUserName,
  locale,
  approval,
  approving,
  rejecting,
  onApprove,
  onReject,
}: {
  message: ChatRoomMessage;
  room: { members?: { agent_id: string; name?: string; role: string }[]; lead_agent_id: string };
  memberName: (id?: string) => string;
  currentUserName?: string;
  locale: string;
  approval?: ChatRoomApproval;
  approving?: boolean;
  rejecting?: boolean;
  onApprove: (id: string) => void;
  onReject: (id: string) => void;
}) {
  const { t } = useT("chat");

  if (message.message_kind === "approval") {
    return (
      <div className="mx-auto w-full max-w-xl rounded-lg border border-warning/30 bg-warning/10 px-3 py-2.5 text-caption">
        <div className="flex items-center gap-1.5 font-medium text-foreground">
          <TriangleAlert className="size-3.5 text-warning" aria-hidden="true" />
          {t(($) => $.room.approvals.needs_confirmation)}
        </div>
        <p className="mt-1 whitespace-pre-wrap text-body">{message.content}</p>
        {approval && approval.status === "pending" && (
          <div className="mt-2 flex gap-2">
            <Button size="sm" disabled={approving} onClick={() => onApprove(approval.id)}>
              <Check className="size-3" />
              {t(($) => $.room.approvals.approve)}
            </Button>
            <Button
              variant="outline"
              size="sm"
              disabled={rejecting}
              onClick={() => onReject(approval.id)}
            >
              {t(($) => $.room.approvals.reject)}
            </Button>
          </div>
        )}
        {approval && approval.status !== "pending" && (
          <div className="mt-1 text-micro text-muted-foreground">
            {approval.status === "approved"
              ? t(($) => $.room.approvals.approved)
              : t(($) => $.room.approvals.rejected)}
          </div>
        )}
      </div>
    );
  }
  if (message.sender_type === "system") {
    return (
      <div className="flex items-center gap-2 py-1 text-micro text-muted-foreground">
        <span className="h-px flex-1 bg-border" aria-hidden="true" />
        <span>
          {message.content} · {timeLabel(message.created_at, locale)}
        </span>
        <span className="h-px flex-1 bg-border" aria-hidden="true" />
      </div>
    );
  }
  const isMember = message.sender_type === "member";
  const sender = isMember
    ? currentUserName?.trim() || t(($) => $.room.messages.you)
    : memberName(message.sender_id);
  const isLeader = !isMember && message.sender_id === room.lead_agent_id;
  if (isMember) {
    return (
      <div className="flex flex-col items-end gap-1">
        <div className="flex items-center gap-1.5 text-micro text-muted-foreground">
          <span className="font-medium text-foreground/80">{sender}</span>
          <span>{timeLabel(message.created_at, locale)}</span>
        </div>
        <div className="min-w-0 max-w-[80%] rounded-2xl bg-muted px-3.5 py-2 text-body">
          <RichContent
            content={message.content}
            density="compact"
            phase="settled"
            className="leading-relaxed"
          />
        </div>
      </div>
    );
  }
  return (
    <div className="flex max-w-[88%] items-start gap-2">
      <ActorAvatar
        actorType="agent"
        actorId={message.sender_id ?? ""}
        name={sender}
        size="sm"
        profileLink={false}
      />
      <div className="flex min-w-0 flex-1 flex-col items-start gap-1">
        <div className="flex items-center gap-1.5 text-micro text-muted-foreground">
          <span className="font-medium text-foreground/80">{sender}</span>
          {isLeader && (
            <span className="rounded-sm bg-muted px-1.5 py-0.5 text-micro">
              {t(($) => $.room.messages.leader)}
            </span>
          )}
          <span>{timeLabel(message.created_at, locale)}</span>
        </div>
        <div className="min-w-0 max-w-[80%] rounded-2xl border border-surface-border bg-surface-raised px-3.5 py-2 text-body">
          <RichContent
            content={message.content}
            density="compact"
            phase="settled"
            className="leading-relaxed"
          />
        </div>
      </div>
    </div>
  );
}
