"use client";

/* eslint-disable i18next/no-literal-string -- DAWE-70 v1 group chat UI ships in Chinese pending locale extraction */

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Button } from "@multica/ui/components/ui/button";
import { useWorkspaceId } from "@multica/core/hooks";
import { squadListOptions } from "@multica/core/workspace/queries";
import { projectListOptions } from "@multica/core/projects/queries";
import { useCreateChatRoom } from "@multica/core/chat/rooms";

export function ChatRoomCreateDialog({
  open,
  onClose,
  onCreated,
}: {
  open: boolean;
  onClose: () => void;
  onCreated: (roomId: string) => void;
}) {
  const wsId = useWorkspaceId();
  const { data: squads = [] } = useQuery({
    ...squadListOptions(wsId ?? ""),
    enabled: !!wsId && open,
  });
  const { data: projects = [] } = useQuery({
    ...projectListOptions(wsId ?? ""),
    enabled: !!wsId && open,
  });
  const createRoom = useCreateChatRoom();
  const [squadId, setSquadId] = useState("");
  const [title, setTitle] = useState("");
  const [projectId, setProjectId] = useState("");
  const [error, setError] = useState<string | null>(null);

  if (!open) return null;

  const submit = async () => {
    setError(null);
    if (!squadId) {
      setError("请选择一个小队");
      return;
    }
    try {
      const room = await createRoom.mutateAsync({
        squad_id: squadId,
        title: title.trim() || undefined,
        project_id: projectId || null,
      });
      setSquadId("");
      setTitle("");
      setProjectId("");
      onCreated(room.id);
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : "创建群聊失败");
    }
  };

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4">
      <div
        role="dialog"
        aria-label="新建群聊"
        className="w-full max-w-md rounded-xl border bg-background p-5 shadow-xl"
      >
        <div className="mb-1 text-base font-semibold">新建群聊</div>
        <p className="mb-4 text-xs text-muted-foreground">
          群聊绑定一个小队，自动带入队长与 Agent 成员；群里只有你一个真人。
        </p>
        <div className="space-y-3">
          <label className="block text-xs font-medium">
            绑定小队
            <select
              aria-label="选择小队"
              className="mt-1 w-full rounded-md border bg-background px-2 py-1.5 text-sm"
              value={squadId}
              onChange={(e) => setSquadId(e.target.value)}
            >
              <option value="">选择小队…</option>
              {squads
                .filter((s) => !s.archived_at)
                .map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.name}
                  </option>
                ))}
            </select>
          </label>
          <label className="block text-xs font-medium">
            群聊名称（可选）
            <input
              aria-label="群聊名称"
              className="mt-1 w-full rounded-md border bg-background px-2 py-1.5 text-sm"
              value={title}
              placeholder="默认使用小队名称"
              onChange={(e) => setTitle(e.target.value)}
            />
          </label>
          <label className="block text-xs font-medium">
            关联项目（可选，继承项目描述与资源）
            <select
              aria-label="选择项目"
              className="mt-1 w-full rounded-md border bg-background px-2 py-1.5 text-sm"
              value={projectId}
              onChange={(e) => setProjectId(e.target.value)}
            >
              <option value="">不关联项目</option>
              {projects.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.title}
                </option>
              ))}
            </select>
          </label>
          {error && <p className="text-xs text-destructive">{error}</p>}
        </div>
        <div className="mt-5 flex justify-end gap-2">
          <Button variant="ghost" size="sm" onClick={onClose}>
            取消
          </Button>
          <Button size="sm" disabled={createRoom.isPending} onClick={() => void submit()}>
            {createRoom.isPending ? "创建中…" : "创建群聊"}
          </Button>
        </div>
      </div>
    </div>
  );
}
