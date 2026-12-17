"use client";

import { MessagesSquare } from "@multica/ui/icons";
import type { AvatarSize } from "@multica/ui/lib/avatar-size";
import { cn } from "@multica/ui/lib/utils";
import type { ChatRoom, Squad } from "@multica/core/types";
import { ActorAvatar } from "../../common/actor-avatar";
import { useT } from "../../i18n";

/**
 * Room identity avatar: the shared actor avatar (squad image, same size and
 * fallback rules as agent/member avatars) plus a small group-chat badge tucked
 * into its bottom-right corner so rooms stay distinguishable from 1:1 chats at
 * a glance without adding a separate list section or full-size icon.
 */
export function ChatRoomAvatar({
  room,
  squad,
  size = "lg",
  className,
}: {
  room: ChatRoom;
  squad?: Squad | null;
  size?: AvatarSize;
  className?: string;
}) {
  const { t } = useT("chat");
  const label = t(($) => $.room.badge);
  const compact = size === "sm";
  return (
    <span className={cn("relative inline-flex shrink-0", className)}>
      <ActorAvatar
        actorType="squad"
        actorId={room.squad_id ?? room.id}
        name={squad?.name ?? room.title}
        avatarUrl={squad?.avatar_url ?? null}
        size={size}
        enableHoverCard
        profileLink={false}
        className="ring-1 ring-inset ring-border"
      />
      <span
        data-chat-room-badge=""
        role="img"
        aria-label={label}
        title={label}
        className={cn(
          "pointer-events-none absolute -right-0.5 -bottom-0.5 inline-flex items-center justify-center rounded-full bg-surface-raised text-muted-foreground ring-1 ring-border",
          compact ? "size-3" : "size-3.5",
        )}
      >
        <MessagesSquare
          className={compact ? "size-2" : "size-2.5"}
          aria-hidden="true"
        />
      </span>
    </span>
  );
}
