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

export interface CollapsibleHistoryItem {
  key: string;
  pinned: boolean;
}

/**
 * Shared collapse rule for every history list (1:1 sessions and mixed
 * session + room lists): pinned rows stay visible, then the first
 * `collapseAfter` unpinned rows, plus any always-visible active row.
 */
export function useHistoryCollapse<T extends CollapsibleHistoryItem>(
  items: T[],
  {
    collapseAfter,
    alwaysVisibleKeys = [],
  }: {
    collapseAfter?: number;
    alwaysVisibleKeys?: Array<string | null | undefined>;
  },
) {
  const [expanded, setExpanded] = useState(false);
  const alwaysVisibleSig = alwaysVisibleKeys.filter(Boolean).join("\u0001");
  const visibleItems = useMemo(() => {
    if (collapseAfter == null) return items;
    const pinned = items.filter((item) => item.pinned);
    const unpinned = items.filter((item) => !item.pinned);
    if (unpinned.length <= collapseAfter || expanded) return items;
    const visibleKeys = new Set(pinned.map((item) => item.key));
    for (const item of unpinned.slice(0, collapseAfter)) {
      visibleKeys.add(item.key);
    }
    for (const key of alwaysVisibleSig ? alwaysVisibleSig.split("\u0001") : []) {
      visibleKeys.add(key);
    }
    return items.filter((item) => visibleKeys.has(item.key));
  }, [items, collapseAfter, expanded, alwaysVisibleSig]);
  const canCollapse =
    collapseAfter != null &&
    items.filter((item) => !item.pinned).length > collapseAfter;
  const hiddenCount = items.length - visibleItems.length;
  return {
    expanded,
    setExpanded,
    toggle: () => setExpanded((current) => !current),
    visibleItems,
    canCollapse,
    hiddenCount,
  };
}

export function HistoryCollapseToggle({
  expanded,
  hiddenCount,
  onToggle,
}: {
  expanded: boolean;
  hiddenCount: number;
  onToggle: () => void;
}) {
  const { t } = useT("chat");
  return (
    <button
      type="button"
      aria-expanded={expanded}
      onClick={onToggle}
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
  );
}

export interface HistoryRenderItem {
  key: string;
  pinned: boolean;
  node: ReactNode;
}

const HISTORY_ITEMS_COMPONENTS: Components<
  HistoryRenderItem,
  { footer?: ReactNode }
> = {
  Footer: ({ context }) => <>{context?.footer}</>,
};

/**
 * Mixed history list (sessions and rooms together). Shares the collapse rule,
 * toggle chrome, row exit animation, and virtualisation threshold with the
 * session-only history list.
 */
export function HistoryItemsList({
  items,
  collapseAfter,
  alwaysVisibleKeys,
  scrollable = false,
}: {
  items: HistoryRenderItem[];
  collapseAfter?: number;
  alwaysVisibleKeys?: Array<string | null | undefined>;
  scrollable?: boolean;
}) {
  const { expanded, visibleItems, canCollapse, hiddenCount, toggle } =
    useHistoryCollapse(items, { collapseAfter, alwaysVisibleKeys });
  const [scrollEl, setScrollEl] = useState<HTMLDivElement | null>(null);
  const virtualize =
    scrollable && visibleItems.length > SESSION_LIST_VIRTUALIZE_AFTER;
  const toggleNode = canCollapse ? (
    <HistoryCollapseToggle
      expanded={expanded}
      hiddenCount={hiddenCount}
      onToggle={toggle}
    />
  ) : null;
  return (
    <div
      ref={setScrollEl}
      className={virtualize ? "overflow-y-auto" : "overflow-visible"}
      style={{ height: virtualize ? "100%" : "auto" }}
    >
      {virtualize && scrollEl ? (
        <Virtuoso
          customScrollParent={scrollEl}
          data={visibleItems}
          defaultItemHeight={56}
          increaseViewportBy={200}
          computeItemKey={(_, item) => item.key}
          itemContent={(_, item) => item.node}
          components={HISTORY_ITEMS_COMPONENTS}
          context={{ footer: toggleNode }}
        />
      ) : (
        <>
          <AnimatePresence initial={false}>
            {visibleItems.map((item) => (
              <SessionExitRow key={item.key}>{item.node}</SessionExitRow>
            ))}
          </AnimatePresence>
          {toggleNode}
        </>
      )}
    </div>
  );
}

// Keep component identities stable, including when there is no archive entry.
// Passing an explicit undefined components prop breaks Virtuoso 4.18 builds.
const COMPONENTS: Components<ChatSession, ListContext> = {
  Footer: ({ context }) => <>{context?.footer}</>,
};

export function SessionExitRow({ children }: { children: ReactNode }) {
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
  const [scrollEl, setScrollEl] = useState<HTMLDivElement | null>(null);
  const items = useMemo(
    () =>
      sessions.map((session) => ({
        key: session.id,
        pinned: !!session.pinned,
        session,
      })),
    [sessions],
  );
  const { expanded, visibleItems, canCollapse, hiddenCount, toggle: toggleCollapse } =
    useHistoryCollapse(items, {
      collapseAfter,
      alwaysVisibleKeys: [alwaysVisibleId],
    });
  const visibleSessions = visibleItems.map((item) => item.session);
  const toggle = canCollapse ? (
    <HistoryCollapseToggle
      expanded={expanded}
      hiddenCount={hiddenCount}
      onToggle={toggleCollapse}
    />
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
