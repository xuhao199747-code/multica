import type { ChatSession } from "../types/chat";
import type { ChatRoom } from "../types/chat-room";

/**
 * The chat unread badge number: total unread assistant *messages* across
 * sessions (IM-style), NOT the number of sessions with unread.
 *
 * Single source of truth for every surface that renders an aggregate chat
 * unread count (web/desktop sidebar, mobile tab bar) — the platforms must
 * show the same N for the same account state. Pure function so mobile can import it directly.
 *
 * `excludeSessionId` drops one session from the sum: the session the user is
 * currently reading. The chat thread list renders that session's own badge
 * as 0 (its unread is about to be cleared by the viewer's auto mark-read),
 * so an aggregate that still counted it would show a number the list can't
 * account for. Callers pass it only while a chat surface is actually showing
 * that session; a background pointer (e.g. a remembered selection while the
 * chat page is closed) must NOT be excluded, or new replies would never
 * badge.
 */
export function countUnreadChatMessages(
  sessions: readonly ChatSession[] | undefined,
  excludeSessionId?: string | null,
  rooms?: readonly ChatRoom[] | undefined,
  excludeRoomId?: string | null,
): number {
  let total = 0;
  for (const s of sessions ?? []) {
    if (s.id === excludeSessionId) continue;
    total += s.unread_count ?? 0;
  }
  // Group chat rooms share the same IM unread-count semantics as 1:1
  // sessions, so every aggregate badge sums both lists through this function.
  for (const room of rooms ?? []) {
    if (room.id === excludeRoomId) continue;
    // Archived rooms are read-only and hidden from the active list, so a
    // stale cached count there must never inflate the aggregate badge.
    if (room.status === "archived") continue;
    total += room.unread_count ?? 0;
  }
  return total;
}
