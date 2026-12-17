"use client";

import { useEffect, useMemo, useRef, useState } from "react";
import { isImeComposing } from "@multica/core/utils";
import { useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import {
  ArrowLeft,
  AtSign,
  Brain,
  Check,
  Pencil,
  RefreshCw,
  Settings,
  Square,
  Trash2,
  TriangleAlert,
  Users,
  X,
} from "@multica/ui/icons";
import { Button } from "@multica/ui/components/ui/button";
import { Input } from "@multica/ui/components/ui/input";
import { Spinner } from "@multica/ui/components/ui/spinner";
import { Textarea } from "@multica/ui/components/ui/textarea";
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
import { cn } from "@multica/ui/lib/utils";
import type { Agent, ChatRoomApproval, ChatRoomMessage, Project } from "@multica/core/types";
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
  useUpdateChatRoom,
} from "@multica/core/chat/rooms";
import { useLocale, useT } from "../../i18n";
import { roomSelectClassName } from "./chat-room-create-dialog";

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

export function ChatRoomView({
  wsId,
  roomId,
  agents,
  projects,
  currentUserName,
  onBack,
  onDeleted,
}: {
  wsId: string;
  roomId: string;
  agents: Agent[];
  projects: Project[];
  currentUserName?: string;
  onBack?: () => void;
  onDeleted?: () => void;
}) {
  const { t } = useT("chat");
  const locale = useLocale();
  const roomQuery = useQuery(chatRoomDetailOptions(wsId, roomId));
  const messagesQuery = useQuery(chatRoomMessagesOptions(wsId, roomId));
  const memoriesQuery = useQuery(chatRoomMemoriesOptions(wsId, roomId));
  const room = roomQuery.data ?? null;
  const messages = messagesQuery.data?.messages ?? [];
  const memories = memoriesQuery.data?.memories ?? [];
  const memoryLimit = memoriesQuery.data?.limit ?? 32;
  const memoryMaxChars = memoriesQuery.data?.max_chars ?? 500;

  const sendMessage = useSendChatRoomMessage(roomId);
  const updateRoom = useUpdateChatRoom(roomId);
  const deleteRoom = useDeleteChatRoom();
  const memberOps = useChatRoomMemberMutations(roomId);
  const memoryOps = useChatRoomMemoryMutations(roomId);
  const taskControls = useChatRoomTaskControls(roomId);
  const { mutate: markRead } = useMarkChatRoomRead(roomId);

  const [draft, setDraft] = useState("");
  const [mentionOpen, setMentionOpen] = useState(false);
  const [mentionIndex, setMentionIndex] = useState(0);
  const [panel, setPanel] = useState<"none" | "members" | "memories" | "settings">("none");
  const [confirmAction, setConfirmAction] = useState<ConfirmAction | null>(null);
  const [newMemory, setNewMemory] = useState("");
  const [editingMemoryId, setEditingMemoryId] = useState<string | null>(null);
  const [editingMemoryText, setEditingMemoryText] = useState("");
  const [settingsTitle, setSettingsTitle] = useState("");
  const [settingsInstructions, setSettingsInstructions] = useState("");
  const [settingsProjectId, setSettingsProjectId] = useState("");
  const [addAgentId, setAddAgentId] = useState("");
  const [reassignTarget, setReassignTarget] = useState<Record<string, string>>({});
  const listRef = useRef<HTMLDivElement>(null);
  const composerRef = useRef<HTMLDivElement>(null);
  const stickToBottomRef = useRef(true);
  const forceScrollRef = useRef(false);
  const lastMarkedSequenceRef = useRef(0);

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
  }, [roomId]);

  useEffect(() => {
    const el = listRef.current;
    if (!el) return;
    if (forceScrollRef.current || stickToBottomRef.current) {
      el.scrollTop = el.scrollHeight;
    }
    forceScrollRef.current = false;
  }, [messages.length]);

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
  const pendingApprovals = useMemo(
    () => (room?.approvals ?? []).filter((a) => a.status === "pending"),
    [room?.approvals],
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

  const handleAddMemory = async () => {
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
      try {
        await memberOps.remove.mutateAsync(action.agentId);
      } catch (err) {
        toastError(err, t(($) => $.room.members.remove_failed));
      }
      return;
    }
    if (action.kind === "delete-memory") {
      try {
        await memoryOps.remove.mutateAsync(action.memoryId);
      } catch (err) {
        toastError(err, t(($) => $.room.memories.delete_failed));
      }
      return;
    }
    if (action.kind === "clear-memories") {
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

  const panelTitle =
    panel === "members"
      ? t(($) => $.room.panel.members)
      : panel === "memories"
        ? t(($) => $.room.panel.memories)
        : panel === "settings"
          ? t(($) => $.room.panel.settings)
          : "";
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

  return (
    <div className="flex min-h-0 flex-1 flex-col @container">
      <div className="flex h-12 shrink-0 items-center gap-1 border-b border-surface-border px-3">
        {onBack && (
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={t(($) => $.room.view.back_aria)}
            onClick={onBack}
          >
            <ArrowLeft />
          </Button>
        )}
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5 truncate text-body font-medium">
            <Users className="size-3.5 shrink-0 text-muted-foreground" aria-hidden="true" />
            <span className="truncate">{room.title}</span>
          </div>
          <div className="truncate text-micro text-muted-foreground">
            {room.members
              ?.map((m) =>
                m.role === "leader"
                  ? t(($) => $.room.view.leader_name, { name: m.name ?? "" })
                  : m.name,
              )
              .join(" · ")}
            {room.project_id
              ? ` · ${t(($) => $.room.view.project_suffix, {
                  name: linkedProject?.title ?? t(($) => $.room.view.project_fallback),
                })}`
              : ""}
          </div>
        </div>
        {room.active_tasks > 0 && (
          <Button
            variant="outline"
            size="sm"
            aria-label={t(($) => $.room.view.stop_all_aria)}
            disabled={taskControls.stopAll.isPending}
            onClick={async () => {
              try {
                const res = await taskControls.stopAll.mutateAsync();
                toast.success(
                  t(($) => $.room.view.stop_all_success, { count: res.stopped }),
                );
              } catch (err) {
                toastError(err, t(($) => $.room.view.stop_all_failed));
              }
            }}
          >
            <Square className="size-3" />
            <span className="hidden @md:inline">{t(($) => $.room.view.stop_all)}</span>
          </Button>
        )}
        <Button
          variant="ghost"
          size="sm"
          aria-label={t(($) => $.room.view.members_aria)}
          aria-expanded={panel === "members"}
          className={cn("px-2", panel === "members" && "bg-accent text-foreground")}
          onClick={() => setPanel(panel === "members" ? "none" : "members")}
        >
          <Users className="size-3.5" />
          <span className="hidden @md:inline">{t(($) => $.room.view.members_tab)}</span>
        </Button>
        <Button
          variant="ghost"
          size="sm"
          aria-label={t(($) => $.room.view.memories_aria)}
          aria-expanded={panel === "memories"}
          className={cn("px-2", panel === "memories" && "bg-accent text-foreground")}
          onClick={() => setPanel(panel === "memories" ? "none" : "memories")}
        >
          <Brain className="size-3.5" />
          <span className="hidden @md:inline">{t(($) => $.room.view.memories_tab)}</span>
        </Button>
        <Button
          variant="ghost"
          size="sm"
          aria-label={t(($) => $.room.view.settings_aria)}
          aria-expanded={panel === "settings"}
          className={cn("px-2", panel === "settings" && "bg-accent text-foreground")}
          onClick={() => setPanel(panel === "settings" ? "none" : "settings")}
        >
          <Settings className="size-3.5" />
          <span className="hidden @md:inline">{t(($) => $.room.view.settings_tab)}</span>
        </Button>
      </div>

      {panel !== "none" && (
        <div className="max-h-[min(24rem,50%)] shrink-0 overflow-y-auto border-b border-surface-border bg-muted/30 px-3 py-3 text-body">
          <div className="mb-2.5 flex items-center justify-between">
            <span className="text-caption font-semibold">{panelTitle}</span>
            <Button
              variant="ghost"
              size="icon-sm"
              aria-label={t(($) => $.room.view.panel_close)}
              onClick={() => setPanel("none")}
            >
              <X className="size-3.5" />
            </Button>
          </div>

          {panel === "members" && (
            <div className="space-y-2">
              {(room.members ?? []).map((m) => (
                <div
                  key={m.agent_id}
                  className="flex items-center justify-between gap-2 rounded-lg border border-surface-border bg-surface-raised px-2.5 py-2"
                >
                  <div className="flex min-w-0 items-center gap-2">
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
                      disabled={memberOps.remove.isPending}
                      onClick={() =>
                        setConfirmAction({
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
              <div className="flex flex-wrap items-center gap-2 pt-1">
                <select
                  aria-label={t(($) => $.room.members.add_aria)}
                  className={cn(roomSelectClassName, "w-auto min-w-40 flex-1 sm:flex-none")}
                  value={addAgentId}
                  disabled={availableToAdd.length === 0 || memberOps.add.isPending}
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
                  disabled={!addAgentId || memberOps.add.isPending}
                  onClick={async () => {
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
                  disabled={!room.squad_id || memberOps.sync.isPending}
                  onClick={async () => {
                    try {
                      await memberOps.sync.mutateAsync();
                      toast.success(t(($) => $.room.members.sync_success));
                    } catch (err) {
                      toastError(err, t(($) => $.room.members.sync_failed));
                    }
                  }}
                >
                  <RefreshCw
                    className={cn("size-3.5", memberOps.sync.isPending && "animate-spin motion-reduce:animate-none")}
                  />
                  {t(($) => $.room.members.sync)}
                </Button>
              </div>
              <p className="text-micro leading-4 text-muted-foreground">
                {t(($) => $.room.members.sync_hint)}
              </p>
            </div>
          )}

          {panel === "memories" && (
            <div className="space-y-2">
              <div className="flex items-center justify-between text-micro text-muted-foreground">
                <span>
                  {t(($) => $.room.memories.count, {
                    count: memories.length,
                    limit: memoryLimit,
                    max: memoryMaxChars,
                  })}
                </span>
              </div>
              <div className="flex flex-wrap gap-2">
                <Input
                  aria-label={t(($) => $.room.memories.add_aria)}
                  className="min-w-40 flex-1"
                  placeholder={t(($) => $.room.memories.add_placeholder, {
                    max: memoryMaxChars,
                  })}
                  maxLength={memoryMaxChars}
                  value={newMemory}
                  onChange={(e) => setNewMemory(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === "Enter" && !isImeComposing(e)) {
                      e.preventDefault();
                      void handleAddMemory();
                    }
                  }}
                />
                <Button
                  size="sm"
                  disabled={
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
                  disabled={memories.length === 0 || memoryOps.clear.isPending}
                  onClick={() => setConfirmAction({ kind: "clear-memories" })}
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
                          onClick={() => {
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
                          disabled={memoryOps.remove.isPending}
                          onClick={() =>
                            setConfirmAction({ kind: "delete-memory", memoryId: m.id })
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
          )}

          {panel === "settings" && (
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
                  className="min-h-16"
                  value={settingsInstructions}
                  onChange={(e) => setSettingsInstructions(e.target.value)}
                />
              </div>
              <div className="space-y-1.5">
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
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <Button
                  size="sm"
                  disabled={!settingsTitle.trim() || updateRoom.isPending}
                  onClick={async () => {
                    if (!settingsTitle.trim()) {
                      toast.error(t(($) => $.room.settings.title_required));
                      return;
                    }
                    try {
                      await updateRoom.mutateAsync({
                        title: settingsTitle.trim(),
                        instructions: settingsInstructions,
                        project_id: settingsProjectId || null,
                        clear_project: !settingsProjectId,
                      });
                      toast.success(t(($) => $.room.settings.save_success));
                    } catch (err) {
                      toastError(err, t(($) => $.room.settings.save_failed));
                    }
                  }}
                >
                  {t(($) => $.room.settings.save)}
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  className="text-destructive"
                  disabled={deleteRoom.isPending}
                  onClick={() => setConfirmAction({ kind: "delete-room" })}
                >
                  <Trash2 className="size-3.5" />
                  {t(($) => $.room.settings.delete)}
                </Button>
              </div>
            </div>
          )}
        </div>
      )}

      {pendingApprovals.length > 0 && (
        <div
          role="status"
          className="flex items-center gap-2 border-b border-warning/30 bg-warning/10 px-3 py-2"
        >
          <TriangleAlert className="size-3.5 shrink-0 text-warning" aria-hidden="true" />
          <span className="min-w-0 flex-1 text-caption text-foreground">
            {t(($) => $.room.approvals.banner, { count: pendingApprovals.length })}
          </span>
        </div>
      )}

      {activeTasks.length > 0 && (
        <div className="flex flex-wrap items-center gap-1.5 border-b border-surface-border px-3 py-2 text-micro">
          {activeTasks.map((task) => (
            <span
              key={task.id}
              title={task.instruction}
              className="inline-flex max-w-full items-center gap-1.5 rounded-full border border-surface-border bg-surface-raised py-0.5 pr-1 pl-2"
            >
              <span
                aria-hidden="true"
                className={cn(
                  "size-1.5 shrink-0 rounded-full",
                  task.state === "paused"
                    ? "bg-warning"
                    : task.state === "queued"
                      ? "bg-muted-foreground"
                      : "bg-success",
                )}
              />
              <span className="max-w-32 truncate font-medium">
                {memberName(task.owner_agent_id)}
              </span>
              <span className="text-muted-foreground">
                {task.state === "paused"
                  ? t(($) => $.room.tasks.paused)
                  : task.state === "queued"
                    ? t(($) => $.room.tasks.queued)
                    : t(($) => $.room.tasks.running)}
              </span>
              <button
                type="button"
                aria-label={t(($) => $.room.tasks.stop_aria)}
                disabled={taskControls.stop.isPending}
                className="rounded-md p-1 text-muted-foreground transition-colors hover:bg-muted hover:text-foreground disabled:opacity-50"
                onClick={async () => {
                  try {
                    await taskControls.stop.mutateAsync(task.id);
                  } catch (err) {
                    toastError(err, t(($) => $.room.tasks.stop_failed));
                  }
                }}
              >
                <Square className="size-2.5" />
              </button>
              {task.state !== "paused" && (
                <select
                  aria-label={t(($) => $.room.tasks.reassign_aria)}
                  className={cn(
                    roomSelectClassName,
                    "h-6 w-auto max-w-32 px-1 text-micro",
                  )}
                  disabled={taskControls.reassign.isPending}
                  value={reassignTarget[task.id] ?? ""}
                  onChange={async (e) => {
                    const target = e.target.value;
                    if (!target) return;
                    setReassignTarget((prev) => ({ ...prev, [task.id]: target }));
                    try {
                      await taskControls.reassign.mutateAsync({
                        taskId: task.id,
                        agentId: target,
                      });
                      toast.success(
                        t(($) => $.room.tasks.reassign_success, {
                          name: memberName(target),
                        }),
                      );
                    } catch (err) {
                      toastError(err, t(($) => $.room.tasks.reassign_failed));
                    } finally {
                      setReassignTarget((prev) => {
                        const next = { ...prev };
                        delete next[task.id];
                        return next;
                      });
                    }
                  }}
                >
                  <option value="">{t(($) => $.room.tasks.reassign_placeholder)}</option>
                  {(room.members ?? [])
                    .filter((m) => m.agent_id !== task.owner_agent_id)
                    .map((m) => (
                      <option key={m.agent_id} value={m.agent_id}>
                        {m.name}
                      </option>
                    ))}
                </select>
              )}
            </span>
          ))}
        </div>
      )}

      <div
        ref={listRef}
        onScroll={handleMessageListScroll}
        className="min-h-0 flex-1 space-y-4 overflow-y-auto px-4 py-4"
      >
        {messages.length === 0 && (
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
            approving={taskControls.approve.isPending}
            rejecting={taskControls.reject.isPending}
            onApprove={async (id) => {
              try {
                await taskControls.approve.mutateAsync(id);
              } catch (err) {
                toastError(err, t(($) => $.room.approvals.approve_failed));
              }
            }}
            onReject={async (id) => {
              try {
                await taskControls.reject.mutateAsync(id);
              } catch (err) {
                toastError(err, t(($) => $.room.approvals.reject_failed));
              }
            }}
          />
        ))}
      </div>

      <div
        ref={composerRef}
        className="relative border-t border-surface-border px-3 py-3"
        onKeyDown={(e) => {
          if (e.key === "Escape" && mentionOpen) {
            e.stopPropagation();
            setMentionOpen(false);
          }
        }}
      >
        {mentionOpen && (
          <div
            role="listbox"
            aria-label={t(($) => $.room.composer.mention_aria)}
            className="absolute bottom-full left-3 z-10 mb-1 w-60 overflow-hidden rounded-lg border border-surface-border bg-popover p-1 shadow-menu"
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
            className="min-h-16 w-full resize-none bg-transparent px-3 py-2 text-body outline-none placeholder:text-muted-foreground"
            placeholder={t(($) => $.room.composer.placeholder)}
            value={draft}
            onChange={(e) => {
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
              if (isImeComposing(e)) return;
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
              onClick={() => {
                setMentionOpen((v) => !v);
                setMentionIndex(0);
              }}
            >
              <AtSign className="size-3.5" />
              {t(($) => $.room.composer.mention_button)}
            </Button>
            <Button
              size="sm"
              disabled={!draft.trim() || sendMessage.isPending}
              onClick={() => void handleSend()}
            >
              {t(($) => $.room.composer.send)}
            </Button>
          </div>
        </div>
      </div>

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
  const kindLabel =
    message.message_kind === "assignment"
      ? t(($) => $.room.messages.kind_assignment)
      : message.message_kind === "reply"
        ? t(($) => $.room.messages.kind_reply)
        : undefined;
  return (
    <div className={cn("flex flex-col gap-1", isMember ? "items-end" : "items-start")}>
      <div className="flex items-center gap-1.5 text-micro text-muted-foreground">
        <span className="font-medium text-foreground/80">{sender}</span>
        {isLeader && (
          <span className="rounded-sm bg-muted px-1.5 py-0.5 text-micro">
            {t(($) => $.room.messages.leader)}
          </span>
        )}
        {kindLabel && (
          <span className="rounded-sm bg-muted px-1.5 py-0.5 text-micro">{kindLabel}</span>
        )}
        <span>{timeLabel(message.created_at, locale)}</span>
      </div>
      <div
        className={cn(
          "max-w-[85%] whitespace-pre-wrap break-words rounded-2xl px-3.5 py-2 text-body",
          isMember
            ? "bg-muted"
            : "border border-surface-border bg-surface-raised",
        )}
      >
        {message.content}
      </div>
    </div>
  );
}
