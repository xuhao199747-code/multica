"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Button } from "@multica/ui/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@multica/ui/components/ui/dialog";
import { Input } from "@multica/ui/components/ui/input";
import { Spinner } from "@multica/ui/components/ui/spinner";
import { useWorkspaceId } from "@multica/core/hooks";
import { squadListOptions } from "@multica/core/workspace/queries";
import { projectListOptions } from "@multica/core/projects/queries";
import { useCreateChatRoom } from "@multica/core/chat/rooms";
import { useT } from "../../i18n";

/** Native select styled to match the shared Input surface. */
export const roomSelectClassName =
  "h-8 w-full min-w-0 rounded-input border border-input bg-transparent px-2.5 py-1 text-body transition-colors outline-none hover:border-ring/70 focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50 disabled:pointer-events-none disabled:cursor-not-allowed disabled:bg-input/50 disabled:opacity-50 aria-invalid:border-destructive aria-invalid:ring-3 aria-invalid:ring-destructive/20 dark:bg-input/30 dark:disabled:bg-input/80";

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
  const { t } = useT("chat");
  const wsId = useWorkspaceId();
  const {
    data: squads = [],
    isLoading: squadsLoading,
    isError: squadsError,
  } = useQuery({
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

  const activeSquads = squads.filter((s) => !s.archived_at);
  const projectOptions =
    lockedProjectId && !projects.some((p) => p.id === lockedProjectId)
      ? [...projects, { id: lockedProjectId, title: t(($) => $.room.create.project_current) }]
      : projects;

  const submit = async () => {
    setError(null);
    if (!squadId) {
      setError(t(($) => $.room.create.squad_required));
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
      setError(
        err instanceof Error && err.message.trim()
          ? err.message
          : t(($) => $.room.create.failed),
      );
    }
  };

  return (
    <Dialog
      open
      onOpenChange={(nextOpen) => {
        if (!nextOpen) handleClose();
      }}
    >
      <DialogContent className="sm:max-w-md" showCloseButton={!createRoom.isPending}>
        <DialogHeader>
          <DialogTitle>{t(($) => $.room.create.title)}</DialogTitle>
          <DialogDescription>{t(($) => $.room.create.description)}</DialogDescription>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault();
            void submit();
          }}
        >
          <div className="space-y-1.5">
            <label
              htmlFor="chat-room-squad"
              className="flex items-center gap-1 text-caption font-medium"
            >
              {t(($) => $.room.create.squad_label)}
              <span className="text-destructive" aria-hidden="true">
                *
              </span>
            </label>
            {squadsError ? (
              <p role="alert" className="text-caption leading-5 text-destructive">
                {t(($) => $.room.create.squad_load_failed)}
              </p>
            ) : (
              <select
                id="chat-room-squad"
                aria-label={t(($) => $.room.create.squad_aria)}
                aria-invalid={!!error && !squadId}
                autoFocus
                className={roomSelectClassName}
                value={squadId}
                disabled={squadsLoading}
                onChange={(e) => {
                  setSquadId(e.target.value);
                  if (error) setError(null);
                }}
              >
                <option value="">
                  {squadsLoading
                    ? t(($) => $.room.create.squad_loading)
                    : t(($) => $.room.create.squad_placeholder)}
                </option>
                {activeSquads.map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.name}
                  </option>
                ))}
              </select>
            )}
            {!squadsLoading && !squadsError && activeSquads.length === 0 && (
              <p className="text-caption text-muted-foreground">
                {t(($) => $.room.create.squad_empty)}
              </p>
            )}
          </div>
          <div className="space-y-1.5">
            <label
              htmlFor="chat-room-title"
              className="block text-caption font-medium"
            >
              {t(($) => $.room.create.title_label)}
            </label>
            <Input
              id="chat-room-title"
              aria-label={t(($) => $.room.create.title_aria)}
              value={title}
              placeholder={t(($) => $.room.create.title_placeholder)}
              onChange={(e) => setTitle(e.target.value)}
            />
          </div>
          <div className="space-y-1.5">
            <label
              htmlFor="chat-room-project"
              className="block text-caption font-medium"
            >
              {lockedProjectId
                ? t(($) => $.room.create.project_label_locked)
                : t(($) => $.room.create.project_label)}
            </label>
            <select
              id="chat-room-project"
              aria-label={t(($) => $.room.create.project_aria)}
              className={roomSelectClassName}
              value={projectId}
              disabled={!!lockedProjectId}
              onChange={(e) => setProjectId(e.target.value)}
            >
              {!lockedProjectId && (
                <option value="">{t(($) => $.room.create.project_none)}</option>
              )}
              {projectOptions.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.title}
                </option>
              ))}
            </select>
            {lockedProjectId && (
              <p className="text-caption text-muted-foreground">
                {t(($) => $.room.create.project_locked_hint)}
              </p>
            )}
          </div>
          {error && (
            <p
              role="alert"
              className="rounded-md bg-destructive/10 px-2.5 py-2 text-caption leading-5 text-destructive"
            >
              {error}
            </p>
          )}
          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              onClick={handleClose}
              disabled={createRoom.isPending}
            >
              {t(($) => $.room.create.cancel)}
            </Button>
            <Button
              type="submit"
              disabled={createRoom.isPending || squadsLoading || squadsError}
              aria-busy={createRoom.isPending || undefined}
            >
              {createRoom.isPending && <Spinner className="size-3.5" />}
              {createRoom.isPending
                ? t(($) => $.room.create.submitting)
                : t(($) => $.room.create.submit)}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
