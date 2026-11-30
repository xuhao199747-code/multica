"use client";

import { useMemo, useState, type ReactNode } from "react";
import { AnimatePresence, motion, useIsPresent } from "motion/react";
import { Virtuoso, type Components } from "react-virtuoso";
import { ChevronDown } from "@multica/ui/icons";
import { useReducedMotion } from "@multica/core/appearance";
import { UI_EASE_OUT, UI_MOTION_DURATION } from "@multica/ui/lib/motion";
import { cn } from "@multica/ui/lib/utils";
import type { ChatSession } from "@multica/core/types";
import { useT } from "../../i18n";

type ListContext = { footer?: ReactNode };

/**
 * Up to this many rows, `animateExit` renders rows directly inside
 * `AnimatePresence` so archiving/deleting a row collapses its height smoothly
 * instead of snapping the rows below upward. Longer lists switch to
 * `<Virtuoso>` over the same outer scroll container (via `customScrollParent`,
 * like `InboxSection` does past its 50-row boundary) so crossing the threshold
 * never swaps the scroller element or resets scroll position.
 */
export const SESSION_LIST_VIRTUALIZE_AFTER = 60;

/** Keep pinned chats plus this many unpinned chats before offering “show more”. */
export const SESSION_LIST_COLLAPSE_AFTER = 6;

// Keep component identities stable, including when there is no archive entry.
// Passing an explicit undefined components prop breaks Virtuoso 4.18 builds.
const COMPONENTS: Components<ChatSession, ListContext> = {
  Footer: ({ context }) => <>{context?.footer}</>,
};

function SessionExitRow({ children }: { children: ReactNode }) {
  const isPresent = useIsPresent();
  const reduceMotion = useReducedMotion();

  return (
    <motion.div
      data-chat-row-exiting={!isPresent ? "" : undefined}
      aria-hidden={!isPresent || undefined}
      initial={false}
      exit={{
        opacity: 0,
        height: 0,
        overflow: "hidden",
        transition: {
          duration: reduceMotion ? 0 : UI_MOTION_DURATION.fast,
          ease: UI_EASE_OUT,
        },
      }}
      className={cn(!isPresent && "pointer-events-none")}
    >
      {children}
    </motion.div>
  );
}

export function SessionHistoryList({
  sessions,
  renderRow,
  footer,
  maxHeight,
  estimatedRowHeight = 56,
  animateExit = false,
  scrollable = true,
  collapseAfter,
  alwaysVisibleId,
}: {
  sessions: ChatSession[];
  renderRow: (session: ChatSession) => ReactNode;
  footer?: ReactNode;
  maxHeight?: number;
  estimatedRowHeight?: number;
  /** Smoothly collapse rows as they leave the list (for small/medium lists). */
  animateExit?: boolean;
  /** Let a parent group own scrolling when several sections share one list. */
  scrollable?: boolean;
  /** Pinned chats stay visible; hide unpinned chats beyond this count. */
  collapseAfter?: number;
  /** Keep the currently open chat visible even when it falls outside the window. */
  alwaysVisibleId?: string | null;
}) {
  const { t } = useT("chat");
  const [scrollEl, setScrollEl] = useState<HTMLDivElement | null>(null);
  const [expanded, setExpanded] = useState(false);
  const visibleSessions = useMemo(() => {
    if (collapseAfter == null) return sessions;
    const pinned = sessions.filter((session) => session.pinned);
    const unpinned = sessions.filter((session) => !session.pinned);
    if (unpinned.length <= collapseAfter || expanded) return sessions;
    const visibleIds = new Set(pinned.map((session) => session.id));
    for (const session of unpinned.slice(0, collapseAfter)) {
      visibleIds.add(session.id);
    }
    if (alwaysVisibleId) visibleIds.add(alwaysVisibleId);
    return sessions.filter((session) => visibleIds.has(session.id));
  }, [sessions, collapseAfter, expanded, alwaysVisibleId]);
  const canCollapse =
    collapseAfter != null &&
    sessions.filter((session) => !session.pinned).length > collapseAfter;
  const hiddenCount = sessions.length - visibleSessions.length;
  const toggle = canCollapse ? (
    <button
      type="button"
      aria-expanded={expanded}
      onClick={() => setExpanded((current) => !current)}
      className="flex w-full items-center justify-center gap-1 rounded-md px-2 py-1 text-center text-caption font-medium text-faint-foreground outline-none transition-colors hover:bg-accent/50 hover:text-muted-foreground focus-visible:ring-1 focus-visible:ring-ring"
    >
      <ChevronDown
        aria-hidden="true"
        className={cn(
          "size-3.5 shrink-0 transition-transform",
          expanded && "rotate-180",
        )}
      />
      {expanded
        ? t(($) => $.list.show_less)
        : t(($) => $.list.show_more, { count: hiddenCount })}
    </button>
  ) : null;
  const listFooter = footer || toggle ? <>{footer}{toggle}</> : undefined;
  const height =
    maxHeight == null
      ? "100%"
      : Math.min(maxHeight, visibleSessions.length * estimatedRowHeight);

  if (animateExit) {
    const virtualize = visibleSessions.length > SESSION_LIST_VIRTUALIZE_AFTER;
    const useScroller = scrollable && (virtualize || maxHeight != null);
    return (
      <div
        ref={setScrollEl}
        data-chat-session-scroller=""
        className={useScroller ? "overflow-y-auto" : "overflow-visible"}
        style={{ height: useScroller ? height : "auto" }}
      >
        {virtualize && useScroller ? (
          scrollEl ? (
            <Virtuoso
              customScrollParent={scrollEl}
              data={visibleSessions}
              defaultItemHeight={estimatedRowHeight}
              increaseViewportBy={200}
              computeItemKey={(_, session) => session.id}
              itemContent={(_, session) => renderRow(session)}
              components={COMPONENTS}
              context={{ footer: listFooter }}
            />
          ) : null
        ) : (
          <>
            <AnimatePresence initial={false}>
              {visibleSessions.map((session) => (
                <SessionExitRow key={session.id}>
                  {renderRow(session)}
                </SessionExitRow>
              ))}
            </AnimatePresence>
            {listFooter}
          </>
        )}
      </div>
    );
  }

  return (
    <Virtuoso
      style={{ height }}
      data={visibleSessions}
      defaultItemHeight={estimatedRowHeight}
      increaseViewportBy={200}
      computeItemKey={(_, session) => session.id}
      itemContent={(_, session) => renderRow(session)}
      components={COMPONENTS}
      context={{ footer: listFooter }}
    />
  );
}
