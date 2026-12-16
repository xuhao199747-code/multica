"use client";

/* eslint-disable i18next/no-literal-string, no-restricted-syntax -- DAWE-70 v1 group chat UI ships in Chinese pending locale extraction */

import { useEffect, useMemo, useRef, useState } from "react";
import { isImeComposing } from "@multica/core/utils";
import { useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import { ArrowLeft, AtSign, Check, Pencil, Square, Trash2, Users, X } from "@multica/ui/icons";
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
  useSendChatRoomMessage,
  useUpdateChatRoom,
} from "@multica/core/chat/rooms";

function timeLabel(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
}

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

  const sendMessage = useSendChatRoomMessage(roomId);
  const updateRoom = useUpdateChatRoom(roomId);
  const deleteRoom = useDeleteChatRoom();
  const memberOps = useChatRoomMemberMutations(roomId);
  const memoryOps = useChatRoomMemoryMutations(roomId);
  const taskControls = useChatRoomTaskControls(roomId);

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

  useEffect(() => {
    if (!room) return;
    setSettingsTitle(room.title);
    setSettingsInstructions(room.instructions ?? "");
    setSettingsProjectId(room.project_id ?? "");
    // eslint-disable-next-line react-hooks/exhaustive-deps -- only reset when the room identity/fields change
  }, [room?.id, room?.title, room?.instructions, room?.project_id]);

  useEffect(() => {
    const el = listRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [messages.length]);

  useEffect(() => {
    if (room && room.unread_count > 0) {
      void apiMarkRead(roomId, room.next_sequence);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- best-effort cursor advance on unread change
  }, [room?.unread_count, room?.next_sequence, roomId]);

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

  const insertMention = (name: string) => {
    setDraft((d) => (d.endsWith("@") ? d : `${d} `) + `@${name} `);
    setMentionOpen(false);
  };

  const handleSend = async () => {
    const content = draft.trim();
    if (!content) return;
    setDraft("");
    setMentionOpen(false);
    try {
      await sendMessage.mutateAsync(content);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "发送失败");
      setDraft(content);
    }
  };

  const handleAddMemory = async () => {
    const text = newMemory.trim();
    if (!text) return;
    try {
      await memoryOps.create.mutateAsync(text);
      setNewMemory("");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "保存群记忆失败");
    }
  };

  if (!room) {
    return (
      <div className="flex flex-1 items-center justify-center text-sm text-muted-foreground">
        {roomQuery.isLoading ? "加载群聊…" : "群聊不存在或已删除"}
      </div>
    );
  }

  const panelTitle =
    panel === "members" ? "群成员" : panel === "memories" ? "群共享记忆" : panel === "settings" ? "群聊设置" : "";

  return (
    <div className="flex min-h-0 flex-1 flex-col @container">
      <div className="flex h-12 shrink-0 items-center gap-2 border-b px-3">
        {onBack && (
          <Button variant="ghost" size="icon-sm" aria-label="返回群聊列表" onClick={onBack}>
            <ArrowLeft />
          </Button>
        )}
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5 truncate text-sm font-medium">
            <Users className="size-3.5 text-muted-foreground" />
            <span className="truncate">{room.title}</span>
          </div>
          <div className="truncate text-[11px] text-muted-foreground">
            {room.members?.map((m) => (m.role === "leader" ? `${m.name}（队长）` : m.name)).join(" · ")}
            {room.project_id ? " · 已关联项目" : ""}
          </div>
        </div>
        {room.active_tasks > 0 && (
          <Button
            variant="outline"
            size="sm"
            onClick={() => void taskControls.stopAll.mutateAsync()}
          >
            <Square className="size-3" />
            全部停止
          </Button>
        )}
        <Button variant="ghost" size="sm" onClick={() => setPanel(panel === "members" ? "none" : "members")}>
          <Users className="size-3.5" />
          成员
        </Button>
        <Button variant="ghost" size="sm" onClick={() => setPanel(panel === "memories" ? "none" : "memories")}>
          记忆
        </Button>
        <Button variant="ghost" size="sm" onClick={() => setPanel(panel === "settings" ? "none" : "settings")}>
          设置
        </Button>
      </div>

      {panel !== "none" && (
        <div className="max-h-72 shrink-0 overflow-y-auto border-b bg-muted/30 p-3 text-sm">
          <div className="mb-2 flex items-center justify-between">
            <span className="text-xs font-semibold">{panelTitle}</span>
            <button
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
                  <div className="flex items-center gap-2">
                    <span className="font-medium">{m.name}</span>
                    <span className="rounded bg-muted px-1.5 py-0.5 text-[11px] text-muted-foreground">
                      {m.role === "leader" ? "队长" : "成员"}
                    </span>
                  </div>
                  {m.role !== "leader" && (
                    <Button
                      variant="ghost"
                      size="sm"
                      onClick={() => void memberOps.remove.mutateAsync(m.agent_id)}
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
                  className="rounded-md border bg-background px-2 py-1 text-sm"
                  value={addAgentId}
                  onChange={(e) => setAddAgentId(e.target.value)}
                >
                  <option value="">选择 Agent…</option>
                  {availableToAdd.map((a) => (
                    <option key={a.id} value={a.id}>
                      {a.name}
                    </option>
                  ))}
                </select>
                <Button
                  size="sm"
                  disabled={!addAgentId}
                  onClick={async () => {
                    await memberOps.add.mutateAsync(addAgentId);
                    setAddAgentId("");
                  }}
                >
                  加入群聊
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  disabled={!room.squad_id}
                  onClick={() => void memberOps.sync.mutateAsync()}
                >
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
              <div className="flex gap-2">
                <input
                  aria-label="新增群记忆"
                  className="min-w-0 flex-1 rounded-md border bg-background px-2 py-1 text-sm"
                  placeholder="写一条群共享事实（最多 500 字）"
                  value={newMemory}
                  onChange={(e) => setNewMemory(e.target.value)}
                />
                <Button size="sm" disabled={!newMemory.trim()} onClick={() => void handleAddMemory()}>
                  添加
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  disabled={memories.length === 0}
                  onClick={() => void memoryOps.clear.mutateAsync()}
                >
                  清空
                </Button>
              </div>
              {memories.length === 0 && (
                <p className="text-xs text-muted-foreground">
                  暂无群记忆。Agent 会自动写入与整理，你手动新增或修改的内容不会被自动整理覆盖。
                </p>
              )}
              {memories.map((m) => (
                <div key={m.id} className="rounded border bg-background px-2 py-1.5">
                  {editingMemoryId === m.id ? (
                    <div className="flex gap-2">
                      <input
                        aria-label="编辑群记忆"
                        className="min-w-0 flex-1 rounded-md border px-2 py-1 text-sm"
                        value={editingMemoryText}
                        onChange={(e) => setEditingMemoryText(e.target.value)}
                      />
                      <Button
                        size="sm"
                        onClick={async () => {
                          await memoryOps.update.mutateAsync({ id: m.id, text: editingMemoryText });
                          setEditingMemoryId(null);
                        }}
                      >
                        保存
                      </Button>
                      <Button variant="ghost" size="sm" onClick={() => setEditingMemoryId(null)}>
                        取消
                      </Button>
                    </div>
                  ) : (
                    <div className="flex items-start justify-between gap-2">
                      <div className="min-w-0">
                        <p className="whitespace-pre-wrap break-words text-sm">{m.text}</p>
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
                          onClick={() => void memoryOps.remove.mutateAsync(m.id)}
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
              <label className="block text-xs font-medium">
                群聊名称
                <input
                  aria-label="群聊名称"
                  className="mt-1 w-full rounded-md border bg-background px-2 py-1 text-sm"
                  value={settingsTitle}
                  onChange={(e) => setSettingsTitle(e.target.value)}
                />
              </label>
              <label className="block text-xs font-medium">
                群聊说明 / 额外规则
                <textarea
                  aria-label="群聊说明"
                  className="mt-1 min-h-16 w-full rounded-md border bg-background px-2 py-1 text-sm"
                  value={settingsInstructions}
                  onChange={(e) => setSettingsInstructions(e.target.value)}
                />
              </label>
              <label className="block text-xs font-medium">
                关联项目
                <select
                  aria-label="关联项目"
                  className="mt-1 w-full rounded-md border bg-background px-2 py-1 text-sm"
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
              <div className="flex items-center gap-2">
                <Button
                  size="sm"
                  onClick={async () => {
                    await updateRoom.mutateAsync({
                      title: settingsTitle,
                      instructions: settingsInstructions,
                      project_id: settingsProjectId || null,
                      clear_project: !settingsProjectId,
                    });
                    toast.success("已保存群聊设置");
                  }}
                >
                  保存设置
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  onClick={async () => {
                    await deleteRoom.mutateAsync(room.id);
                    onDeleted?.();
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
        <div className="space-y-1 border-b bg-amber-50/60 px-3 py-2 dark:bg-amber-950/20">
          {pendingApprovals.map((a) => (
            <div key={a.id} className="flex items-center justify-between gap-2 rounded border bg-background px-2 py-1.5 text-xs">
              <span className="min-w-0 flex-1">{a.summary}</span>
              <div className="flex shrink-0 gap-1">
                <Button size="sm" onClick={() => void taskControls.approve.mutateAsync(a.id)}>
                  <Check className="size-3" />
                  批准
                </Button>
                <Button variant="outline" size="sm" onClick={() => void taskControls.reject.mutateAsync(a.id)}>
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
            <span key={t.id} className="inline-flex items-center gap-1 rounded-full border bg-muted/40 px-2 py-0.5">
              <span className="font-medium">{memberName(t.owner_agent_id)}</span>
              <span className="text-muted-foreground">
                {t.state === "paused" ? "等待确认" : t.state === "queued" ? "排队中" : "执行中"}
              </span>
              {t.state !== "paused" && (
                <button
                  aria-label="停止该任务"
                  className="ml-1 rounded p-0.5 hover:bg-muted"
                  onClick={() => void taskControls.stop.mutateAsync(t.id)}
                >
                  <Square className="size-2.5" />
                </button>
              )}
              <select
                aria-label="重新指派"
                className="ml-1 rounded border bg-background px-1 text-[11px]"
                value={reassignTarget[t.id] ?? ""}
                onChange={(e) => {
                  const target = e.target.value;
                  setReassignTarget((prev) => ({ ...prev, [t.id]: target }));
                  if (target) void taskControls.reassign.mutateAsync({ taskId: t.id, agentId: target });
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
            </span>
          ))}
        </div>
      )}

      <div ref={listRef} className="min-h-0 flex-1 space-y-3 overflow-y-auto px-4 py-3">
        {messages.length === 0 && (
          <p className="py-8 text-center text-sm text-muted-foreground">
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
            onApprove={(id) => void taskControls.approve.mutateAsync(id)}
            onReject={(id) => void taskControls.reject.mutateAsync(id)}
          />
        ))}
      </div>

      <div className="relative border-t px-3 py-2">
        {mentionOpen && (
          <div
            role="listbox"
            aria-label="@成员选择器"
            className="absolute bottom-full left-3 z-10 mb-1 w-56 overflow-hidden rounded-md border bg-popover shadow-lg"
          >
            <button
              className="flex w-full items-center gap-2 px-2 py-1.5 text-left text-sm hover:bg-muted"
              onClick={() => insertMention("all")}
            >
              <AtSign className="size-3.5" />
              @all（唤醒全体）
            </button>
            {(room.members ?? []).map((m) => (
              <button
                key={m.agent_id}
                className="flex w-full items-center gap-2 px-2 py-1.5 text-left text-sm hover:bg-muted"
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
          className="min-h-16 w-full resize-none rounded-md border bg-background px-3 py-2 text-sm outline-none"
          placeholder="在群里说点什么…（不 @ 默认队长先接，@成员 只叫它，@all 唤醒全体）"
          value={draft}
          onChange={(e) => {
            const next = e.target.value;
            setDraft(next);
            if (next.endsWith("@")) setMentionOpen(true);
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
          <Button variant="ghost" size="sm" onClick={() => setMentionOpen((v) => !v)}>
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
}

function RoomMessageRow({
  message,
  room,
  memberName,
  approval,
  onApprove,
  onReject,
}: {
  message: ChatRoomMessage;
  room: { members?: { agent_id: string; name?: string; role: string }[]; lead_agent_id: string };
  memberName: (id?: string) => string;
  approval?: ChatRoomApproval;
  onApprove: (id: string) => void;
  onReject: (id: string) => void;
}) {
  if (message.message_kind === "approval") {
    return (
      <div className="mx-auto max-w-xl rounded-lg border border-amber-300 bg-amber-50 px-3 py-2 text-xs dark:border-amber-800 dark:bg-amber-950/30">
        <div className="font-medium">需要确认</div>
        <p className="mt-0.5 whitespace-pre-wrap">{message.content}</p>
        {approval && approval.status === "pending" && (
          <div className="mt-2 flex gap-2">
            <Button size="sm" onClick={() => onApprove(approval.id)}>
              <Check className="size-3" />
              批准
            </Button>
            <Button variant="outline" size="sm" onClick={() => onReject(approval.id)}>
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
  return (
    <div className={cn("flex flex-col gap-1", isMember ? "items-end" : "items-start")}>
      <div className="flex items-center gap-1.5 text-[11px] text-muted-foreground">
        <span className="font-medium text-foreground/80">{sender}</span>
        {isLeader && <span className="rounded bg-muted px-1 text-[10px]">队长</span>}
        {message.message_kind !== "message" && message.message_kind !== "system" && (
          <span className="rounded bg-muted px-1 text-[10px]">{message.message_kind}</span>
        )}
        <span>{timeLabel(message.created_at)}</span>
      </div>
      <div
        className={cn(
          "max-w-[85%] whitespace-pre-wrap break-words rounded-lg px-3 py-2 text-sm",
          isMember ? "bg-primary text-primary-foreground" : "border bg-muted/40",
        )}
      >
        {message.content}
      </div>
    </div>
  );
}

async function apiMarkRead(roomId: string, sequence: number) {
  try {
    const { api } = await import("@multica/core/api");
    await api.markChatRoomRead(roomId, sequence);
  } catch {
    // best-effort read cursor advance
  }
}
