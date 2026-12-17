"use client";

import { useState } from "react";
import { toast } from "sonner";
import { Pencil, Trash2 } from "@multica/ui/icons";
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
import type { ChatRoom, Squad } from "@multica/core/types";
import { useDeleteChatRoom, useUpdateChatRoom } from "@multica/core/chat/rooms";
import { DeferredTooltip } from "../../common/deferred-tooltip";
import {
  RowActionsMenu,
  RowActionsPointMenu,
  handleRowActivationKey,
  type RowActionItem,
} from "../../common/row-actions-menu";
import {
  CLOSED_ROW_MENU,
  shouldOpenRowMenu,
  type RowMenuState,
} from "../../common/point-menu";
import { useLocale, useT } from "../../i18n";
import { ChatRoomAvatar } from "./chat-room-avatar";
import { SessionRenameInput } from "./session-rename-input";

function formatRoomTime(dateStr: string, locale: string): string {
  const d = new Date(dateStr);
  const now = new Date();
  if (d.toDateString() === now.toDateString()) {
    return d.toLocaleTimeString(locale, { hour: "2-digit", minute: "2-digit" });
  }
  if (d.getFullYear() === now.getFullYear()) {
    return d.toLocaleDateString(locale, { month: "numeric", day: "numeric" });
  }
  return d.toLocaleDateString(locale);
}

function roomPreview(content: string): string {
  // Sidebar previews are one plain line: strip Markdown/code punctuation so a
  // structured reply doesn't show raw **, | --- | or fences in the list.
  return content
    .replace(/```[\s\S]*?```/g, " ")
    .replace(/!\[[^\]]*\]\([^)]*\)/g, " ")
    .replace(/\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/^\s*\|?\s*:?-{3,}.*$/gm, " ")
    .replace(/^\s{0,3}#{1,6}\s+/gm, "")
    .replace(/^\s*[-+*]\s+/gm, "")
    .replace(/[`*_~|]/g, " ")
    .replace(/\s+/g, " ")
    .trim()
    .slice(0, 120);
}

function RoomRowAction({
  icon,
  label,
  onClick,
  danger,
}: {
  icon: React.ReactNode;
  label: string;
  onClick: () => void;
  danger?: boolean;
}) {
  return (
    <DeferredTooltip
      content={label}
      trigger={
        <button
          type="button"
          aria-label={label}
          onPointerDown={(e) => {
            e.preventDefault();
            e.stopPropagation();
          }}
          onClick={(e) => {
            e.stopPropagation();
            e.preventDefault();
            onClick();
          }}
          className={cn(
            "inline-flex size-7 items-center justify-center rounded-xs text-muted-foreground transition-colors focus-visible:outline-none",
            danger
              ? "hover:bg-destructive/10 hover:text-destructive focus-visible:bg-destructive/10 focus-visible:text-destructive"
              : "hover:bg-accent hover:text-foreground focus-visible:bg-accent focus-visible:text-foreground",
          )}
        >
          {icon}
        </button>
      }
    />
  );
}

/**
 * Sidebar row for a group chat. Mirrors the 1:1 session row DOM and
 * interaction model: a focusable div row (so inline rename inputs and menu
 * triggers are valid descendants), hover icon actions, a compact touch menu
 * from RowActionsMenu, and the same right-click menu via RowActionsPointMenu.
 */
export function ChatRoomListRow({
  room,
  active,
  onSelect,
  squad,
  onDeleted,
  className,
  ...props
}: {
  room: ChatRoom;
  active: boolean;
  onSelect: (roomId: string) => void;
  squad?: Squad | null;
  onDeleted?: (roomId: string) => void;
} & Omit<React.HTMLAttributes<HTMLDivElement>, "onSelect">) {
  const { t } = useT("chat");
  const locale = useLocale();
  const updateRoom = useUpdateChatRoom(room.id);
  const deleteRoom = useDeleteChatRoom();
  const [renaming, setRenaming] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [contextMenu, setContextMenu] = useState<RowMenuState>(CLOSED_ROW_MENU);
  const last = room.last_message;
  const unread = room.unread_count ?? 0;
  const pending = room.pending_approvals ?? 0;
  const running = (room.active_tasks ?? 0) > 0;
  const pendingLabel = t(($) => $.room.list.pending_approvals, { count: pending });
  const unreadLabel = t(($) => $.room.list.unread, { count: unread });

  const commitRename = async (value: string) => {
    setRenaming(false);
    const title = value.trim();
    if (!title || title === room.title) return;
    try {
      await updateRoom.mutateAsync({ title });
      toast.success(t(($) => $.room.list.rename_success));
    } catch {
      toast.error(t(($) => $.room.list.rename_failed));
    }
  };

  const rowActions: RowActionItem[] = [
    {
      key: "rename",
      icon: <Pencil className="size-3.5" />,
      label: t(($) => $.room.list.rename),
      onSelect: () => setRenaming(true),
    },
    {
      key: "delete",
      icon: <Trash2 className="size-3.5" />,
      label: t(($) => $.room.settings.delete),
      danger: true,
      onSelect: () => setConfirmDelete(true),
    },
  ];

  return (
    <div className={cn("group/row relative", className)}>
      <div
        tabIndex={0}
        aria-current={active ? "true" : undefined}
        onClick={() => {
          if (!renaming) onSelect(room.id);
        }}
        onKeyDown={(e) => {
          if (renaming) return;
          handleRowActivationKey(e, () => onSelect(room.id));
        }}
        onContextMenu={(e) => {
          if (renaming || !shouldOpenRowMenu(e)) return;
          e.preventDefault();
          setContextMenu({ open: true, point: { x: e.clientX, y: e.clientY } });
        }}
        className={cn(
          "group/row relative flex h-14 min-w-0 cursor-default items-center gap-3 rounded-md px-2 outline-none transition-colors focus-visible:ring-1 focus-visible:ring-ring",
          active ? "bg-accent" : "hover:bg-accent/50",
        )}
        {...props}
      >
        <ChatRoomAvatar room={room} squad={squad} size="lg" />
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5">
            {renaming ? (
              <div className="min-w-0 flex-1">
                <SessionRenameInput
                  initialValue={room.title}
                  ariaLabel={t(($) => $.room.header.rename)}
                  onSubmit={(value) => void commitRename(value)}
                  onCancel={() => setRenaming(false)}
                />
              </div>
            ) : (
              <span
                className={cn(
                  "min-w-0 flex-1 truncate text-body",
                  unread > 0 ? "font-semibold text-foreground" : "font-medium",
                )}
              >
                {room.title}
              </span>
            )}
            {last?.created_at && (
              <span className="ml-auto shrink-0 text-micro text-muted-foreground">
                {formatRoomTime(last.created_at, locale)}
              </span>
            )}
          </div>
          <div className="mt-0.5 flex items-center gap-2">
            <div className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden text-caption">
              {running && (
                <span
                  role="img"
                  aria-label={t(($) => $.room.list.running)}
                  title={t(($) => $.room.list.running)}
                  className="size-1.5 shrink-0 rounded-full bg-success"
                />
              )}
              {last?.content ? (
                <span
                  className={cn(
                    "block min-w-0 flex-1 truncate",
                    unread > 0 ? "text-foreground" : "text-muted-foreground",
                  )}
                >
                  {last.sender_type === "member"
                    ? t(($) => $.room.list.you_prefix)
                    : ""}
                  {roomPreview(last.content)}
                </span>
              ) : (
                <span className="block min-w-0 flex-1 truncate text-muted-foreground">
                  {t(($) => $.room.list.no_messages)}
                </span>
              )}
            </div>
            {pending > 0 && (
              <span
                aria-label={pendingLabel}
                title={pendingLabel}
                className="inline-flex h-[18px] min-w-[18px] shrink-0 items-center justify-center rounded-full bg-warning/20 px-1 text-micro font-semibold text-warning"
              >
                {pending}
              </span>
            )}
            {unread > 0 && (
              <span
                aria-label={unreadLabel}
                title={unreadLabel}
                className="inline-flex h-[18px] min-w-[18px] shrink-0 items-center justify-center rounded-full bg-primary px-1 text-micro font-semibold text-primary-foreground"
              >
                {unread > 99 ? "99+" : unread}
              </span>
            )}
          </div>
        </div>

        {!renaming && (
          <RowActionsMenu
            label={t(($) => $.room.list.actions_aria)}
            groups={[rowActions]}
          />
        )}

        {!renaming && (
          <div className="absolute inset-y-0 right-1 hidden items-center gap-0.5 rounded-md bg-gradient-to-l from-accent from-40% to-transparent pl-10 pr-1 [@media(hover:hover)]:group-hover/row:flex [@media(hover:hover)]:group-focus-within/row:flex">
            {rowActions.map((action) => (
              <RoomRowAction
                key={action.key}
                icon={action.icon}
                label={action.label}
                danger={action.danger}
                onClick={action.onSelect}
              />
            ))}
          </div>
        )}
      </div>

      <RowActionsPointMenu
        menu={contextMenu}
        onOpenChange={(open) =>
          setContextMenu((current) => ({ ...current, open }))
        }
        groups={[rowActions]}
      />

      <AlertDialog open={confirmDelete} onOpenChange={setConfirmDelete}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t(($) => $.room.settings.delete_title)}</AlertDialogTitle>
            <AlertDialogDescription>
              {t(($) => $.room.settings.delete_description, { title: room.title })}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t(($) => $.room.settings.cancel)}</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              onClick={() => {
                void deleteRoom.mutateAsync(room.id).then(
                  () => onDeleted?.(room.id),
                  () => toast.error(t(($) => $.room.settings.delete_failed)),
                );
              }}
            >
              {t(($) => $.room.settings.delete)}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
