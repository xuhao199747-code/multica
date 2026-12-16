"use client";

/* eslint-disable i18next/no-literal-string -- DAWE-70 v1 group chat UI ships in Chinese pending locale extraction */

import { useEffect, useState } from "react";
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
  lockedProjectId,
}: {
  open: boolean;
  onClose: () => void;
  onCreated: (roomId: string) => void;
  /** When opened from a project menu, preselect and lock the project link. */
  lockedProjectId?: string;
}) {
  // Keep workspace-dependent hooks out of the tree until the dialog is opened,
  // so the always-mounted entry in ChatPage does not require a workspace provider.
  if (!open) return null;
  return (
    <ChatRoomCreateDialogContent
      onClose={onClose}
      onCreated={onCreated}
      lockedProjectId={lockedProjectId}
    />
  );
}

function ChatRoomCreateDialogContent({
  onClose,
  onCreated,
  lockedProjectId,
}: {
  onClose: () => void;
  onCreated: (roomId: string) => void;
  lockedProjectId?: string;
}) {
  const wsId = useWorkspaceId();
  const { data: squads = [], isLoading: squadsLoading } = useQuery({
    ...squadListOptions(wsId ?? ""),
    enabled: !!wsId,
  });
  const { data: projects = [] } = useQuery({
    ...projectListOptions(wsId ?? ""),
    enabled: !!wsId,
  });
  const createRoom = useCreateChatRoom();
  const [squadId, setSquadId] = useState("");
  const [title, setTitle] = useState("");
  const [projectId, setProjectId] = useState(lockedProjectId ?? "");
  const [error, setError] = useState<string | null>(null);

  const resetForm = () => {
    setSquadId("");
    setTitle("");
    setProjectId(lockedProjectId ?? "");
    setError(null);
  };

  const handleClose = () => {
    if (createRoom.isPending) return;
    resetForm();
    onClose();
  };

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") handleClose();
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- close only depends on pending state
  }, [createRoom.isPending]);

  const activeSquads = squads.filter((s) => !s.archived_at);
  const projectOptions =
    lockedProjectId && !projects.some((p) => p.id === lockedProjectId)
      ? [...projects, { id: lockedProjectId, title: "当前项目" }]
      : projects;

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
      resetForm();
      onCreated(room.id);
      onClose();
    } catch (err) {
      setError(err instanceof Error && err.message.trim() ? err.message : "创建群聊失败");
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) handleClose();
      }}
    >
      <div
        role="dialog"
        aria-modal="true"
        aria-label="新建群聊"
        className="w-full max-w-md rounded-xl border bg-background p-5 shadow-floating"
      >
        <form
          onSubmit={(e) => {
            e.preventDefault();
            void submit();
          }}
        >
          <div className="mb-1 text-base font-semibold">新建群聊</div>
          <p className="mb-4 text-caption text-muted-foreground">
            群聊绑定一个小队，自动带入队长与 Agent 成员；群里只有你一个真人。
          </p>
          <div className="space-y-3">
            <label className="block text-caption font-medium">
              绑定小队 <span className="text-destructive">*</span>
              <select
                aria-label="选择小队"
                aria-invalid={!!error && !squadId}
                autoFocus
                className="mt-1 w-full rounded-md border bg-background px-2 py-1.5 text-body"
                value={squadId}
                onChange={(e) => {
                  setSquadId(e.target.value);
                  if (error) setError(null);
                }}
              >
                <option value="">{squadsLoading ? "加载小队中…" : "选择小队…"}</option>
                {activeSquads.map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.name}
                  </option>
                ))}
              </select>
            </label>
            {!squadsLoading && activeSquads.length === 0 && (
              <p className="text-caption text-muted-foreground">
                暂无可用小队，请先在小队页面创建一个小队。
              </p>
            )}
            <label className="block text-caption font-medium">
              群聊名称（可选）
              <input
                aria-label="群聊名称"
                className="mt-1 w-full rounded-md border bg-background px-2 py-1.5 text-body"
                value={title}
                placeholder="默认使用小队名称"
                onChange={(e) => setTitle(e.target.value)}
              />
            </label>
            <label className="block text-caption font-medium">
              {lockedProjectId
                ? "关联项目（已锁定当前项目）"
                : "关联项目（可选，继承项目描述与资源）"}
              <select
                aria-label="选择项目"
                className="mt-1 w-full rounded-md border bg-background px-2 py-1.5 text-body disabled:cursor-not-allowed disabled:opacity-70"
                value={projectId}
                disabled={!!lockedProjectId}
                onChange={(e) => setProjectId(e.target.value)}
              >
                {!lockedProjectId && <option value="">不关联项目</option>}
                {projectOptions.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.title}
                  </option>
                ))}
              </select>
            </label>
            {lockedProjectId && (
              <p className="text-caption text-muted-foreground">
                已关联当前项目，创建后群聊将继承该项目描述与资源。
              </p>
            )}
            {error && (
              <p role="alert" className="text-caption text-destructive">
                {error}
              </p>
            )}
          </div>
          <div className="mt-5 flex justify-end gap-2">
            <Button type="button" variant="ghost" size="sm" onClick={handleClose}>
              取消
            </Button>
            <Button type="submit" size="sm" disabled={createRoom.isPending || squadsLoading}>
              {createRoom.isPending ? "创建中…" : "创建群聊"}
            </Button>
          </div>
        </form>
      </div>
    </div>
  );
}
