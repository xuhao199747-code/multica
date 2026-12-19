"use client";

import { useEffect, useState } from "react";
import { toast } from "sonner";
import {
  Archive,
  ArchiveRestore,
  Link2,
  Pencil,
  Pin,
  PinOff,
  Square,
  Trash2,
} from "@multica/ui/icons";
import { cn } from "@multica/ui/lib/utils";
import { copyText } from "@multica/ui/lib/clipboard";
import { Spinner } from "@multica/ui/components/ui/spinner";
import { paths, useWorkspaceSlug } from "@multica/core/paths";
import { resolveClickIntent, useOptionalNavigation } from "../../navigation";
import { createLogger } from "@multica/core/logger";
import type { ChatRoom, Squad } from "@multica/core/types";
import {
  useDeleteChatRoom,
  useSetChatRoomArchived,
  useSetChatRoomPinned,
  useStopAllChatRoomTasks,
  useUpdateChatRoom,
} from "@multica/core/chat/rooms";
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
import { ChatRowAction, ChatRowConfirm } from "./chat-row-controls";
import { SessionRenameInput } from "./session-rename-input";

const logger = createLogger("chat.rooms");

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

/**
 * Sidebar row for a group chat. Mirrors the 1:1 session row DOM and
 * interaction model: fixed-height focusable row, same hover strip and shared
 * RowActionsMenu / RowActionsPointMenu (touch ⋯ and right-click), same action
 * order and copy: history → pin/unpin + stop/archive, archived → unarchive +
 * delete, plus inline confirm on the second line. Group rooms intentionally
 * omit 1:1-only "move project" (room settings owns project) and "copy link"
 * (rooms have no per-room web URL).
 */
export function ChatRoomListRow({
  room,
  active,
  onSelect,
  squad,
  onDeleted,
  onArchived,
  archivedView = false,
  className,
  ...props
}: {
  room: ChatRoom;
  active: boolean;
  onSelect: (roomId: string) => void;
  squad?: Squad | null;
  onDeleted?: (roomId: string) => void;
  onArchived?: (roomId: string) => void;
  archivedView?: boolean;
} & Omit<React.HTMLAttributes<HTMLDivElement>, "onSelect">) {
  const { t } = useT("chat");
  const { t: tLayout } = useT("layout");
  const locale = useLocale();
  const slug = useWorkspaceSlug();
  const navigation = useOptionalNavigation();
  const openInNewTab = navigation?.openInNewTab;
  const getShareableUrl = navigation?.getShareableUrl;
  const roomHref = slug ? `${paths.workspace(slug).chat()}?room=${room.id}` : null;
  const updateRoom = useUpdateChatRoom(room.id);
  const deleteRoom = useDeleteChatRoom();
  const setPinned = useSetChatRoomPinned();
  const setArchived = useSetChatRoomArchived();
  const stopAll = useStopAllChatRoomTasks(room.id);
  const [renaming, setRenaming] = useState(false);
  const [confirmingDelete, setConfirmingDelete] = useState(false);
  const [confirmingStop, setConfirmingStop] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [contextMenu, setContextMenu] = useState<RowMenuState>(CLOSED_ROW_MENU);
  const last = room.last_message;
  const unread = active || archivedView ? 0 : (room.unread_count ?? 0);
  const pending = room.pending_approvals ?? 0;
  const routing = room.routing === true;
  const running = (room.active_tasks ?? 0) > 0;
  const pendingLabel = t(($) => $.room.list.pending_approvals, { count: pending });
  const unreadLabel = t(($) => $.room.list.unread, { count: unread });
  const isConfirmingAction = confirmingDelete || confirmingStop;

  useEffect(() => {
    if (confirmingStop && !running) setConfirmingStop(false);
  }, [confirmingStop, running]);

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

  const handleConfirmDelete = () => {
    void deleteRoom.mutateAsync(room.id).then(
      () => {
        setConfirmingDelete(false);
        onDeleted?.(room.id);
      },
      () => {
        setConfirmingDelete(false);
        toast.error(t(($) => $.room.settings.delete_failed));
      },
    );
  };

  const handleConfirmStop = () => {
    setStopping(true);
    void stopAll.mutateAsync().then(
      () => setConfirmingStop(false),
      (err) => {
        logger.warn("stopAll.error (list row)", { roomId: room.id, err });
        setConfirmingStop(false);
      },
    ).finally(() => setStopping(false));
  };

  // One list drives every action surface — hover strip, touch ⋯ menu and
  // right-click menu — with the same ordering and labels as 1:1 chat rows.
  const rowActions: RowActionItem[] = archivedView
    ? [
        {
          key: "unarchive",
          icon: <ArchiveRestore className="size-3.5" />,
          label: t(($) => $.list.unarchive),
          onSelect: () =>
            setArchived.mutate({ roomId: room.id, archived: false }),
        },
        {
          key: "delete",
          icon: <Trash2 className="size-3.5" />,
          label: t(($) => $.session_history.row_delete_aria),
          danger: true,
          onSelect: () => setConfirmingDelete(true),
        },
      ]
    : [
        {
          key: "pin",
          icon: room.pinned ? (
            <PinOff className="size-3.5" />
          ) : (
            <Pin className="size-3.5 -rotate-45" />
          ),
          label: room.pinned
            ? t(($) => $.list.unpin)
            : t(($) => $.list.pin),
          onSelect: () =>
            setPinned.mutate({ roomId: room.id, pinned: !room.pinned }),
        },
        running
          ? {
              key: "stop",
              icon: <Square className="size-3 fill-current" />,
              label: t(($) => $.session_history.row_stop_aria),
              danger: true,
              onSelect: () => setConfirmingStop(true),
            }
          : {
              key: "archive",
              icon: <Archive className="size-3.5" />,
              label: t(($) => $.list.archive),
              onSelect: () => {
                setArchived.mutate({ roomId: room.id, archived: true });
                onArchived?.(room.id);
              },
            },
      ];

  // Menu-only entries: touch/right-click menus have room for rename and
  // copy-link, the hover strip keeps its two quick actions (mirrors 1:1 rows).
  const menuActions: RowActionItem[] = archivedView
    ? []
    : [
        {
          key: "rename",
          icon: <Pencil className="size-3.5" />,
          label: t(($) => $.header.rename),
          onSelect: () => setRenaming(true),
        },
        ...(roomHref && getShareableUrl
          ? [
              {
                key: "copy-link",
                icon: <Link2 className="size-3.5" />,
                label: tLayout(($) => $.rail.copy_link),
                onSelect: () => {
                  void copyText(getShareableUrl(roomHref)).then((ok) => {
                    if (ok) toast.success(tLayout(($) => $.rail.link_copied));
                  });
                },
              },
            ]
          : []),
      ];

  return (
    <div className={cn("group/row relative", className)}>
      <div
        tabIndex={0}
        aria-current={active ? "true" : undefined}
        onClick={(e) => {
          if (isConfirmingAction || renaming) return;
          if (roomHref && getShareableUrl && !openInNewTab && resolveClickIntent(e) !== "push") {
            window.open(getShareableUrl(roomHref), "_blank", "noopener,noreferrer");
            return;
          }
          onSelect(room.id);
        }}
        onAuxClick={(e) => {
          if (isConfirmingAction || renaming || e.defaultPrevented || e.button !== 1) return;
          if (openInNewTab) return;
          if (!roomHref || !getShareableUrl) return;
          e.preventDefault();
          window.open(getShareableUrl(roomHref), "_blank", "noopener,noreferrer");
        }}
        onKeyDown={(e) => {
          if (isConfirmingAction || renaming) return;
          handleRowActivationKey(e, () => onSelect(room.id));
        }}
        onContextMenu={(e) => {
          if (isConfirmingAction || renaming || !shouldOpenRowMenu(e)) return;
          e.preventDefault();
          setContextMenu({ open: true, point: { x: e.clientX, y: e.clientY } });
        }}
        className={cn(
          "group/row relative flex h-14 min-w-0 cursor-default items-center gap-3 rounded-md px-2 outline-none transition-colors focus-visible:ring-1 focus-visible:ring-ring",
          active ? "bg-accent" : "hover:bg-accent/50",
          isConfirmingAction && "bg-destructive/5 hover:bg-destructive/5",
        )}
        {...props}
      >
        <ChatRoomAvatar room={room} squad={squad} size="lg" />
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5">
            {room.pinned && (
              <Pin
                aria-label={t(($) => $.list.pinned)}
                className="size-3 shrink-0 -rotate-45 fill-current text-muted-foreground"
              />
            )}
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
            <span className="ml-auto shrink-0 text-micro text-muted-foreground">
              {last?.created_at
                ? formatRoomTime(last.created_at, locale)
                : formatRoomTime(room.updated_at, locale)}
            </span>
          </div>
          <div className="mt-0.5 flex items-center gap-2">
            {confirmingDelete ? (
              <ChatRowConfirm
                label={t(($) => $.session_history.delete_dialog.title)}
                cancelText={t(($) => $.session_history.delete_dialog.cancel)}
                confirmText={
                  deleteRoom.isPending
                    ? t(($) => $.session_history.delete_dialog.confirming)
                    : t(($) => $.session_history.delete_dialog.confirm)
                }
                pending={deleteRoom.isPending}
                onCancel={() => setConfirmingDelete(false)}
                onConfirm={handleConfirmDelete}
              />
            ) : confirmingStop ? (
              <ChatRowConfirm
                label={t(($) => $.session_history.stop_dialog.title)}
                cancelText={t(($) => $.session_history.stop_dialog.cancel)}
                confirmText={
                  stopping || stopAll.isPending
                    ? t(($) => $.session_history.stop_dialog.confirming)
                    : t(($) => $.session_history.stop_dialog.confirm)
                }
                pending={stopping || stopAll.isPending}
                onCancel={() => setConfirmingStop(false)}
                onConfirm={handleConfirmStop}
              />
            ) : (
              <>
                <div className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden text-caption">
                  {routing ? (
                    <span
                      data-room-list-routing="true"
                      className="flex min-w-0 flex-1 items-center gap-1.5 text-muted-foreground"
                    >
                      <Spinner aria-hidden className="size-3 shrink-0" />
                      <span className="truncate">{t(($) => $.room.list.assigning)}</span>
                    </span>
                  ) : running ? (
                    <span
                      data-room-list-typing="true"
                      className="flex min-w-0 flex-1 items-center gap-1.5 text-success"
                    >
                      <Spinner aria-hidden className="size-3 shrink-0" />
                      <span className="truncate">{t(($) => $.list.typing)}</span>
                    </span>
                  ) : last?.content ? (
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
                    className="inline-flex h-[18px] min-w-[18px] shrink-0 items-center justify-center rounded-full bg-[oklch(0.62_0.14_18)] px-1 text-micro font-semibold text-white"
                  >
                    {unread > 99 ? "99+" : unread}
                  </span>
                )}
              </>
            )}
          </div>
        </div>

        {!isConfirmingAction && !renaming && (
          <RowActionsMenu
            label={t(($) => $.room.list.actions_aria)}
            groups={[rowActions, menuActions]}
          />
        )}

        {!isConfirmingAction && !renaming && (
          <div className="absolute inset-y-0 right-1 hidden items-center gap-0.5 rounded-md bg-gradient-to-l from-accent from-40% to-transparent pl-10 pr-1 [@media(hover:hover)]:group-hover/row:flex [@media(hover:hover)]:group-focus-within/row:flex">
            {rowActions.map((action) => (
              <ChatRowAction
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
        groups={[rowActions, menuActions]}
      />
    </div>
  );
}
