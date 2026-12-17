"use client";

/* eslint-disable i18next/no-literal-string, no-restricted-syntax -- DAWE-70 v1 group chat UI ships in Chinese pending locale extraction */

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
  Users,
  X,
} from "@multica/ui/icons";
import { Button } from "@multica/ui/components/ui/button";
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

function timeLabel(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
}

function toastError(err: unknown, fallback: string) {
  // Backend error strings are untranslated English; keep the Chinese action label
  // user-facing and leave the raw detail for debugging.
  if (err instanceof Error && err.message.trim()) {
    console.debug("[chat-room]", fallback, err.message);
  }
  toast.error(fallback);
}

function charCount(text: string): number {
  return Array.from(text).length;
}

const MESSAGE_KIND_LABELS: Record<string, string> = {
  assignment: "派活",
  reply: "回复",
};

export function ChatRoomView({
  wsId,
  roomId,
  agents,
  projects,
  onBack,
  onDeleted,
}: {
  wsId: string;
  roomId: string;
  agents: Agent[];
  projects: Project[];
  onBack?: () => void;
  onDeleted?: () => void;
}) {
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
  const [panel, setPanel] = useState<"none" | "members" | "memories" | "settings">("none");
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

  const insertMention = (name: string) => {
    setDraft((d) => {
      const base = d.endsWith("@") ? d.slice(0, -1) : d;
      const needsSpace = base.length > 0 && !/\s$/.test(base);
      return `${base}${needsSpace ? " " : ""}@${name} `;
    });
    setMentionOpen(false);
  };

  const handleSend = async () => {
    const content = draft.trim();
    if (!content) return;
    forceScrollRef.current = true;
    setDraft("");
    setMentionOpen(false);
    try {
      await sendMessage.mutateAsync(content);
    } catch (err) {
      toastError(err, "发送失败");
      setDraft(content);
    }
  };

  const handleAddMemory = async () => {
    const text = newMemory.trim();
    if (!text) return;
    if (charCount(text) > memoryMaxChars) {
      toast.error(`群记忆不能超过 ${memoryMaxChars} 字`);
      return;
    }
    if (memories.length >= memoryLimit) {
      toast.error(`群记忆已达上限（${memoryLimit} 条）`);
      return;
    }
    try {
      await memoryOps.create.mutateAsync(text);
      setNewMemory("");
    } catch (err) {
      toastError(err, "保存群记忆失败");
    }
  };

  const handleSaveMemory = async (memoryId: string) => {
    const text = editingMemoryText.trim();
    if (!text) {
      toast.error("群记忆内容不能为空");
      return;
    }
    if (charCount(text) > memoryMaxChars) {
      toast.error(`群记忆不能超过 ${memoryMaxChars} 字`);
      return;
    }
    try {
      await memoryOps.update.mutateAsync({ id: memoryId, text });
      setEditingMemoryId(null);
    } catch (err) {
      toastError(err, "更新群记忆失败");
    }
  };

  if (!room) {
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-2 text-body text-muted-foreground">
        <span>{roomQuery.isLoading ? "加载群聊…" : "群聊不存在或已删除"}</span>
        {!roomQuery.isLoading && onBack && (
          <Button variant="outline" size="sm" onClick={onBack}>
            返回列表
          </Button>
        )}
      </div>
    );
  }

  const panelTitle =
    panel === "members" ? "群成员" : panel === "memories" ? "群共享记忆" : panel === "settings" ? "群聊设置" : "";
  const newMemoryChars = charCount(newMemory.trim());
  const editingMemoryChars = charCount(editingMemoryText.trim());

  return (
    <div className="flex min-h-0 flex-1 flex-col @container">
      <div className="flex h-12 shrink-0 items-center gap-1.5 border-b px-3">
        {onBack && (
          <Button variant="ghost" size="icon-sm" aria-label="返回群聊列表" onClick={onBack}>
            <ArrowLeft />
          </Button>
        )}
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5 truncate text-body font-medium">
            <Users className="size-3.5 shrink-0 text-muted-foreground" />
            <span className="truncate">{room.title}</span>
          </div>
          <div className="truncate text-[11px] text-muted-foreground">
            {room.members?.map((m) => (m.role === "leader" ? `${m.name}（队长）` : m.name)).join(" · ")}
            {room.project_id ? ` · 项目：${linkedProject?.title ?? "已关联项目"}` : ""}
          </div>
        </div>
        {room.active_tasks > 0 && (
          <Button
            variant="outline"
            size="sm"
            aria-label="全部停止"
            disabled={taskControls.stopAll.isPending}
            onClick={async () => {
              try {
                const res = await taskControls.stopAll.mutateAsync();
                toast.success(`已停止 ${res.stopped} 个任务`);
              } catch (err) {
                toastError(err, "停止全部任务失败");
              }
            }}
          >
            <Square className="size-3" />
            <span className="hidden @md:inline">全部停止</span>
          </Button>
        )}
        <Button
          variant="ghost"
          size="sm"
          aria-label="群成员"
          aria-expanded={panel === "members"}
          className="px-2"
          onClick={() => setPanel(panel === "members" ? "none" : "members")}
        >
          <Users className="size-3.5" />
          <span className="hidden @md:inline">成员</span>
        </Button>
        <Button
          variant="ghost"
          size="sm"
          aria-label="群共享记忆"
          aria-expanded={panel === "memories"}
          className="px-2"
          onClick={() => setPanel(panel === "memories" ? "none" : "memories")}
        >
          <Brain className="size-3.5" />
          <span className="hidden @md:inline">记忆</span>
        </Button>
        <Button
          variant="ghost"
          size="sm"
          aria-label="群聊设置"
          aria-expanded={panel === "settings"}
          className="px-2"
          onClick={() => setPanel(panel === "settings" ? "none" : "settings")}
        >
          <Settings className="size-3.5" />
          <span className="hidden @md:inline">设置</span>
        </Button>
      </div>

      {panel !== "none" && (
        <div className="max-h-72 shrink-0 overflow-y-auto border-b bg-muted/30 p-3 text-body">
          <div className="mb-2 flex items-center justify-between">
            <span className="text-caption font-semibold">{panelTitle}</span>
            <button
              type="button"
              aria-label="关闭面板"
              className="rounded p-1 text-muted-foreground hover:bg-muted"
              onClick={() => setPanel("none")}
            >
              <X className="size-3.5" />
            </button>
          </div>

          {panel === "members" && (
            <div className="space-y-2">
              {(room.members ?? []).map((m) => (
                <div key={m.agent_id} className="flex items-center justify-between gap-2 rounded border bg-background px-2 py-1.5">
                  <div className="flex min-w-0 items-center gap-2">
                    <span className="truncate font-medium">{m.name ?? m.agent_id.slice(0, 8)}</span>
                    <span className="rounded bg-muted px-1.5 py-0.5 text-[11px] text-muted-foreground">
                      {m.role === "leader" ? "队长" : "成员"}
                    </span>
                    {m.archived && (
                      <span className="rounded bg-muted px-1.5 py-0.5 text-[11px] text-muted-foreground">
                        已归档
                      </span>
                    )}
                  </div>
                  {m.role !== "leader" && (
                    <Button
                      variant="ghost"
                      size="sm"
                      disabled={memberOps.remove.isPending}
                      onClick={async () => {
                        if (!window.confirm(`从群聊中移除「${m.name ?? "该成员"}」？`)) return;
                        try {
                          await memberOps.remove.mutateAsync(m.agent_id);
                        } catch (err) {
                          toastError(err, "移除成员失败");
                        }
                      }}
                    >
                      <Trash2 className="size-3.5" />
                      移除
                    </Button>
                  )}
                </div>
              ))}
              <div className="flex flex-wrap items-center gap-2 pt-1">
                <select
                  aria-label="添加成员"
                  className="rounded-md border bg-background px-2 py-1 text-body"
                  value={addAgentId}
                  disabled={availableToAdd.length === 0 || memberOps.add.isPending}
                  onChange={(e) => setAddAgentId(e.target.value)}
                >
                  <option value="">
                    {availableToAdd.length === 0 ? "没有可添加的 Agent" : "选择 Agent…"}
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
                      toast.success("已加入群聊");
                    } catch (err) {
                      toastError(err, "添加成员失败");
                    }
                  }}
                >
                  加入群聊
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  disabled={!room.squad_id || memberOps.sync.isPending}
                  onClick={async () => {
                    try {
                      await memberOps.sync.mutateAsync();
                      toast.success("已同步小队成员");
                    } catch (err) {
                      toastError(err, "同步小队成员失败");
                    }
                  }}
                >
                  <RefreshCw className={cn("size-3.5", memberOps.sync.isPending && "animate-spin")} />
                  同步小队成员
                </Button>
              </div>
              <p className="text-[11px] text-muted-foreground">
                建群时从花名册快照带入，小队后续变化不会自动同步；需要时点「同步小队成员」。
              </p>
            </div>
          )}

          {panel === "memories" && (
            <div className="space-y-2">
              <div className="flex items-center justify-between text-[11px] text-muted-foreground">
                <span>
                  共 {memories.length}/{memoryLimit} 条，每条最多 {memoryMaxChars} 字
                </span>
              </div>
              <div className="flex gap-2">
                <input
                  aria-label="新增群记忆"
                  className="min-w-0 flex-1 rounded-md border bg-background px-2 py-1 text-body"
                  placeholder={`写一条群共享事实（最多 ${memoryMaxChars} 字）`}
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
                  添加
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  disabled={memories.length === 0 || memoryOps.clear.isPending}
                  onClick={async () => {
                    if (!window.confirm("清空全部群共享记忆？此操作不可撤销。")) return;
                    try {
                      await memoryOps.clear.mutateAsync();
                      toast.success("已清空群记忆");
                    } catch (err) {
                      toastError(err, "清空群记忆失败");
                    }
                  }}
                >
                  清空
                </Button>
              </div>
              {newMemoryChars > memoryMaxChars && (
                <p className="text-[11px] text-destructive">
                  已超出 {newMemoryChars - memoryMaxChars} 字
                </p>
              )}
              {memories.length === 0 && (
                <p className="text-caption text-muted-foreground">
                  暂无群记忆。Agent 会自动写入与整理，你手动新增或修改的内容不会被自动整理覆盖。
                </p>
              )}
              {memories.map((m) => (
                <div key={m.id} className="rounded border bg-background px-2 py-1.5">
                  {editingMemoryId === m.id ? (
                    <div className="space-y-1.5">
                      <div className="flex gap-2">
                        <input
                          aria-label="编辑群记忆"
                          className="min-w-0 flex-1 rounded-md border px-2 py-1 text-body"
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
                          保存
                        </Button>
                        <Button variant="ghost" size="sm" onClick={() => setEditingMemoryId(null)}>
                          取消
                        </Button>
                      </div>
                      {editingMemoryChars > memoryMaxChars && (
                        <p className="text-[11px] text-destructive">
                          已超出 {editingMemoryChars - memoryMaxChars} 字
                        </p>
                      )}
                    </div>
                  ) : (
                    <div className="flex items-start justify-between gap-2">
                      <div className="min-w-0">
                        <p className="whitespace-pre-wrap break-words text-body">{m.text}</p>
                        <span className="text-[11px] text-muted-foreground">
                          {m.origin === "manual" || m.protected ? "人工内容（自动整理不会覆盖）" : "自动整理"}
                        </span>
                      </div>
                      <div className="flex shrink-0 gap-1">
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          aria-label="编辑记忆"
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
                          aria-label="删除记忆"
                          disabled={memoryOps.remove.isPending}
                          onClick={async () => {
                            try {
                              await memoryOps.remove.mutateAsync(m.id);
                            } catch (err) {
                              toastError(err, "删除群记忆失败");
                            }
                          }}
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
            <div className="space-y-2">
              <label className="block text-caption font-medium">
                群聊名称
                <input
                  aria-label="群聊名称"
                  className="mt-1 w-full rounded-md border bg-background px-2 py-1 text-body"
                  value={settingsTitle}
                  onChange={(e) => setSettingsTitle(e.target.value)}
                />
              </label>
              <label className="block text-caption font-medium">
                群聊说明 / 额外规则
                <textarea
                  aria-label="群聊说明"
                  className="mt-1 min-h-16 w-full rounded-md border bg-background px-2 py-1 text-body"
                  value={settingsInstructions}
                  onChange={(e) => setSettingsInstructions(e.target.value)}
                />
              </label>
              <label className="block text-caption font-medium">
                关联项目
                <select
                  aria-label="关联项目"
                  className="mt-1 w-full rounded-md border bg-background px-2 py-1 text-body"
                  value={settingsProjectId}
                  onChange={(e) => setSettingsProjectId(e.target.value)}
                >
                  <option value="">不关联项目</option>
                  {projects.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.title}
                    </option>
                  ))}
                </select>
              </label>
              <div className="flex flex-wrap items-center gap-2">
                <Button
                  size="sm"
                  disabled={!settingsTitle.trim() || updateRoom.isPending}
                  onClick={async () => {
                    if (!settingsTitle.trim()) {
                      toast.error("群聊名称不能为空");
                      return;
                    }
                    try {
                      await updateRoom.mutateAsync({
                        title: settingsTitle.trim(),
                        instructions: settingsInstructions,
                        project_id: settingsProjectId || null,
                        clear_project: !settingsProjectId,
                      });
                      toast.success("已保存群聊设置");
                    } catch (err) {
                      toastError(err, "保存群聊设置失败");
                    }
                  }}
                >
                  保存设置
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  disabled={deleteRoom.isPending}
                  onClick={async () => {
                    if (!window.confirm(`删除群聊「${room.title}」？群消息、任务与群记忆都会被清除。`)) return;
                    try {
                      await deleteRoom.mutateAsync(room.id);
                      onDeleted?.();
                    } catch (err) {
                      toastError(err, "删除群聊失败");
                    }
                  }}
                >
                  <Trash2 className="size-3.5" />
                  删除群聊
                </Button>
              </div>
            </div>
          )}
        </div>
      )}

      {pendingApprovals.length > 0 && (
        <div className="space-y-1 border-b bg-warning/10 px-3 py-2">
          {pendingApprovals.map((a) => (
            <div key={a.id} className="flex items-center justify-between gap-2 rounded border bg-background px-2 py-1.5 text-caption">
              <span className="min-w-0 flex-1">{a.summary}</span>
              <div className="flex shrink-0 gap-1">
                <Button
                  size="sm"
                  disabled={taskControls.approve.isPending}
                  onClick={async () => {
                    try {
                      await taskControls.approve.mutateAsync(a.id);
                    } catch (err) {
                      toastError(err, "批准失败");
                    }
                  }}
                >
                  <Check className="size-3" />
                  批准
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  disabled={taskControls.reject.isPending}
                  onClick={async () => {
                    try {
                      await taskControls.reject.mutateAsync(a.id);
                    } catch (err) {
                      toastError(err, "拒绝失败");
                    }
                  }}
                >
                  拒绝
                </Button>
              </div>
            </div>
          ))}
        </div>
      )}

      {activeTasks.length > 0 && (
        <div className="flex flex-wrap gap-1.5 border-b px-3 py-1.5 text-[11px]">
          {activeTasks.map((t) => (
            <span
              key={t.id}
              title={t.wait_reason ? `${t.instruction}\n${t.wait_reason}` : t.instruction}
              className="inline-flex items-center gap-1 rounded-full border bg-muted/40 px-2 py-0.5"
            >
              <span className="font-medium">{memberName(t.owner_agent_id)}</span>
              <span className="text-muted-foreground">
                {t.state === "paused"
                  ? "等待确认"
                  : t.state === "queued"
                    ? t.wait_reason
                      ? `排队中 · ${t.wait_reason}`
                      : "排队中"
                    : "执行中"}
              </span>
              <button
                type="button"
                aria-label="停止该任务"
                disabled={taskControls.stop.isPending}
                className="ml-1 rounded p-0.5 hover:bg-muted disabled:opacity-50"
                onClick={async () => {
                  try {
                    await taskControls.stop.mutateAsync(t.id);
                  } catch (err) {
                    toastError(err, "停止任务失败");
                  }
                }}
              >
                <Square className="size-2.5" />
              </button>
              {t.state !== "paused" && (
                <select
                  aria-label="重新指派"
                  className="ml-1 rounded border bg-background px-1 text-[11px]"
                  disabled={taskControls.reassign.isPending}
                  value={reassignTarget[t.id] ?? ""}
                  onChange={async (e) => {
                    const target = e.target.value;
                    if (!target) return;
                    setReassignTarget((prev) => ({ ...prev, [t.id]: target }));
                    try {
                      await taskControls.reassign.mutateAsync({ taskId: t.id, agentId: target });
                      toast.success(`已重新指派给 ${memberName(target)}`);
                    } catch (err) {
                      toastError(err, "重新指派失败");
                    } finally {
                      setReassignTarget((prev) => {
                        const next = { ...prev };
                        delete next[t.id];
                        return next;
                      });
                    }
                  }}
                >
                  <option value="">重新指派…</option>
                  {(room.members ?? [])
                    .filter((m) => m.agent_id !== t.owner_agent_id)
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
        className="min-h-0 flex-1 space-y-3 overflow-y-auto px-4 py-3"
      >
        {messages.length === 0 && (
          <p className="py-8 text-center text-body text-muted-foreground">
            还没有消息。直接说话默认由队长先接；用 @ 可以只叫某位成员，@all 唤醒全体。
          </p>
        )}
        {messages.map((m) => (
          <RoomMessageRow
            key={m.id}
            message={m}
            room={room}
            memberName={memberName}
            approval={m.metadata?.approval_id ? approvalById.get(String(m.metadata.approval_id)) : undefined}
            approving={taskControls.approve.isPending}
            rejecting={taskControls.reject.isPending}
            onApprove={async (id) => {
              try {
                await taskControls.approve.mutateAsync(id);
              } catch (err) {
                toastError(err, "批准失败");
              }
            }}
            onReject={async (id) => {
              try {
                await taskControls.reject.mutateAsync(id);
              } catch (err) {
                toastError(err, "拒绝失败");
              }
            }}
          />
        ))}
      </div>

      <div
        ref={composerRef}
        className="relative border-t px-3 py-2"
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
            aria-label="@成员选择器"
            className="absolute bottom-full left-3 z-10 mb-1 w-56 overflow-hidden rounded-md border bg-popover shadow-menu"
          >
            <button
              type="button"
              role="option"
              aria-selected={false}
              className="flex w-full items-center gap-2 px-2 py-1.5 text-left text-body hover:bg-muted"
              onClick={() => insertMention("all")}
            >
              <AtSign className="size-3.5" />
              @all（唤醒全体）
            </button>
            {(room.members ?? []).map((m) => (
              <button
                type="button"
                role="option"
                aria-selected={false}
                key={m.agent_id}
                className="flex w-full items-center gap-2 px-2 py-1.5 text-left text-body hover:bg-muted"
                onClick={() => insertMention(m.name ?? "")}
              >
                <AtSign className="size-3.5" />
                {m.name}
                {m.role === "leader" && (
                  <span className="ml-auto text-[10px] text-muted-foreground">队长</span>
                )}
              </button>
            ))}
          </div>
        )}
        <textarea
          aria-label="群聊消息输入框"
          className="min-h-16 w-full resize-none rounded-md border bg-background px-3 py-2 text-body outline-none"
          placeholder="在群里说点什么…（不 @ 默认队长先接，@成员 只叫它，@all 唤醒全体）"
          value={draft}
          onChange={(e) => {
            const next = e.target.value;
            setDraft(next);
            if (next.endsWith("@")) setMentionOpen(true);
            else if (mentionOpen && !next.includes("@")) setMentionOpen(false);
          }}
          onKeyDown={(e) => {
            if (isImeComposing(e)) return;
            if (e.key === "Enter" && !e.shiftKey) {
              e.preventDefault();
              void handleSend();
            }
          }}
        />
        <div className="mt-1.5 flex items-center justify-between gap-2">
          <Button
            variant="ghost"
            size="sm"
            aria-expanded={mentionOpen}
            onClick={() => setMentionOpen((v) => !v)}
          >
            <AtSign className="size-3.5" />
            @ 成员
          </Button>
          <Button size="sm" disabled={!draft.trim() || sendMessage.isPending} onClick={() => void handleSend()}>
            发送
          </Button>
        </div>
      </div>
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
  approval,
  approving,
  rejecting,
  onApprove,
  onReject,
}: {
  message: ChatRoomMessage;
  room: { members?: { agent_id: string; name?: string; role: string }[]; lead_agent_id: string };
  memberName: (id?: string) => string;
  approval?: ChatRoomApproval;
  approving?: boolean;
  rejecting?: boolean;
  onApprove: (id: string) => void;
  onReject: (id: string) => void;
}) {
  if (message.message_kind === "approval") {
    return (
      <div className="mx-auto max-w-xl rounded-lg border border-warning/30 bg-warning/10 px-3 py-2 text-caption">
        <div className="font-medium">需要确认</div>
        <p className="mt-0.5 whitespace-pre-wrap">{message.content}</p>
        {approval && approval.status === "pending" && (
          <div className="mt-2 flex gap-2">
            <Button size="sm" disabled={approving} onClick={() => onApprove(approval.id)}>
              <Check className="size-3" />
              批准
            </Button>
            <Button variant="outline" size="sm" disabled={rejecting} onClick={() => onReject(approval.id)}>
              拒绝
            </Button>
          </div>
        )}
        {approval && approval.status !== "pending" && (
          <div className="mt-1 text-[11px] text-muted-foreground">
            {approval.status === "approved" ? "已批准" : "已拒绝"}
          </div>
        )}
      </div>
    );
  }
  if (message.sender_type === "system") {
    return (
      <div className="text-center text-[11px] text-muted-foreground">
        {message.content} · {timeLabel(message.created_at)}
      </div>
    );
  }
  const isMember = message.sender_type === "member";
  const sender = isMember ? "大王" : memberName(message.sender_id);
  const isLeader = !isMember && message.sender_id === room.lead_agent_id;
  const kindLabel = MESSAGE_KIND_LABELS[message.message_kind];
  return (
    <div className={cn("flex flex-col gap-1", isMember ? "items-end" : "items-start")}>
      <div className="flex items-center gap-1.5 text-[11px] text-muted-foreground">
        <span className="font-medium text-foreground/80">{sender}</span>
        {isLeader && <span className="rounded bg-muted px-1 text-[10px]">队长</span>}
        {kindLabel && <span className="rounded bg-muted px-1 text-[10px]">{kindLabel}</span>}
        <span>{timeLabel(message.created_at)}</span>
      </div>
      <div
        className={cn(
          "max-w-[85%] whitespace-pre-wrap break-words rounded-lg px-3 py-2 text-body",
          isMember ? "bg-primary text-primary-foreground" : "border bg-muted/40",
        )}
      >
        {message.content}
      </div>
    </div>
  );
}
