"use client";

import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ClipboardEvent,
  type ReactNode,
} from "react";
import { isImeComposing } from "@multica/core/utils";
import { useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import {
  Brain,
  Check,
  Clock,
  CornerUpLeft,
  FolderKanban,
  MoreHorizontal,
  Pause,
  Pencil,
  Play,
  Plus,
  RefreshCw,
  Search,
  Settings2,
  Square,
  Trash2,
  TriangleAlert,
  Users,
  X,
} from "@multica/ui/icons";
import { Button } from "@multica/ui/components/ui/button";
import { IconButton } from "@multica/ui/components/common/icon-button";
import { TooltipHint } from "@multica/ui/components/common/tooltip-hint";
import { CopyCheckIcon } from "@multica/ui/components/common/copy-check-icon";
import { Input } from "@multica/ui/components/ui/input";
import { Spinner } from "@multica/ui/components/ui/spinner";
import { copyText } from "@multica/ui/lib/clipboard";
import { AttachmentList } from "../../issues/components/comment-card";
import { FileDropOverlay, useFileDropZone, type ContentEditorRef } from "../../editor";
import {
  useCoordinatedUploads,
  type UploadDraftBinding,
} from "../../editor/use-coordinated-uploads";
import { StorageLimitNotice } from "../../billing/storage-limit-notice";
import { api } from "@multica/core/api";
import { useChatStore } from "@multica/core/chat";
import type { DraftUpload } from "@multica/core/drafts";
import { Textarea } from "@multica/ui/components/ui/textarea";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@multica/ui/components/ui/dialog";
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
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@multica/ui/components/ui/dropdown-menu";
import { cn } from "@multica/ui/lib/utils";
import type {
  Agent,
  ChatRoomApproval,
  ChatRoomMessage,
  ChatRoomMessageSearchResult,
  ChatRoomRoutine,
  ChatRoomRoutineRun,
  Project,
  Squad,
} from "@multica/core/types";
import {
  chatRoomDetailOptions,
  chatRoomMemoriesOptions,
  chatRoomMessagesOptions,
  chatRoomRoutinesOptions,
  useChatRoomMemoryMutations,
  useChatRoomRoutineMutations,
  useChatRoomMemberMutations,
  useChatRoomTaskControls,
  useDeleteChatRoom,
  useMarkChatRoomRead,
  useSendChatRoomMessage,
  useUpdateChatRoom,
} from "@multica/core/chat/rooms";
import { ActorAvatar } from "../../common/actor-avatar";
import { RichContent } from "../../rich-content";
import { ChatRoomAvatar } from "./chat-room-avatar";
import { LiveTaskMessageRow } from "./chat-message-list";
import { BreadcrumbHeader } from "../../layout/breadcrumb-header";
import { useLocale, useT } from "../../i18n";
import { roomSelectClassName } from "./chat-room-create-dialog";
import { SessionRenameInput } from "./session-rename-input";
import { CHAT_COLUMN, CHAT_GUTTER } from "./chat-column";
import { ChatAttachmentTray } from "./chat-attachment-tray";
import { ChatAddMenu } from "./chat-add-menu";

const EMPTY_DRAFT_UPLOADS: DraftUpload[] = [];
const EMPTY_UPLOAD_CTX = {};
const INERT_UPLOAD_GATE = {
  uploading: false,
  onUploadingChange: () => {},
  isBlocked: () => false,
};
const ROOM_BOTTOM_STICK_THRESHOLD = 80;

function draftUploadBinding(draftKey: string): UploadDraftBinding {
  return {
    registryKey: `chat-room:${draftKey}`,
    getUploads: () => useChatStore.getState().inputDraftAttachments[draftKey] ?? EMPTY_DRAFT_UPLOADS,
    addUpload: (u) => useChatStore.getState().addInputDraftUpload(draftKey, u),
    settleUpload: (id, att) => useChatStore.getState().settleInputDraftUpload(draftKey, id, att),
    failUpload: (id, err) => useChatStore.getState().failInputDraftUpload(draftKey, id, err),
    removeUpload: (id) => useChatStore.getState().removeInputDraftUpload(draftKey, id),
    getBody: () => useChatStore.getState().inputDrafts[draftKey] ?? "",
    appendToBody: (md) => useChatStore.getState().appendToInputDraft(draftKey, md),
  };
}

function timeLabel(iso: string, locale: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleTimeString(locale, { hour: "2-digit", minute: "2-digit" });
}

function toastError(err: unknown, fallback: string) {
  // Backend error strings are untranslated English; keep the localized action
  // label user-facing and leave the raw detail for debugging.
  if (err instanceof Error && err.message.trim()) {
    console.debug("[chat-room]", fallback, err.message);
  }
  toast.error(fallback);
}

function charCount(text: string): number {
  return Array.from(text).length;
}

type ConfirmAction =
  | { kind: "remove-member"; agentId: string; name: string }
  | { kind: "delete-memory"; memoryId: string }
  | { kind: "clear-memories" }
  | { kind: "delete-room" };

type RoomDialog = "none" | "members" | "memories" | "settings" | "project" | "tasks" | "search" | "routines";

export function ChatRoomView({
  wsId,
  roomId,
  agents,
  projects,
  squads = [],
  currentUserName,
  leading,
  onBack,
  onDeleted,
}: {
  wsId: string;
  roomId: string;
  agents: Agent[];
  projects: Project[];
  squads?: Squad[];
  currentUserName?: string;
  /** Far-left header control, mirroring ChatSessionHeader's `leading`. */
  leading?: ReactNode;
  onBack?: () => void;
  onDeleted?: () => void;
}) {
  const { t } = useT("chat");
  const { t: tCommon } = useT("common");
  const locale = useLocale();
  const roomQuery = useQuery(chatRoomDetailOptions(wsId, roomId));
  const messagesQuery = useQuery(chatRoomMessagesOptions(wsId, roomId));
  const memoriesQuery = useQuery(chatRoomMemoriesOptions(wsId, roomId));
  const room = roomQuery.data ?? null;
  const memories = memoriesQuery.data?.memories ?? [];
  const memoryLimit = memoriesQuery.data?.limit ?? 32;
  const memoryMaxChars = memoriesQuery.data?.max_chars ?? 500;
  const memoryEssentialBudgetBytes = memoriesQuery.data?.essential_budget_bytes ?? 8000;
  const memoryEssentialUsedBytes = memoriesQuery.data?.essential_used_bytes ?? 0;
  const memoryEssentialCount =
    memoriesQuery.data?.essential_count ??
    memories.filter((m) => m.layer !== "searchable").length;
  const memorySearchableCount =
    memoriesQuery.data?.searchable_count ??
    memories.filter((m) => m.layer === "searchable").length;
  const squad = squads.find((item) => item.id === room?.squad_id);

  const sendMessage = useSendChatRoomMessage(roomId);
  const updateRoom = useUpdateChatRoom(roomId);
  const deleteRoom = useDeleteChatRoom();
  const memberOps = useChatRoomMemberMutations(roomId);
  const memoryOps = useChatRoomMemoryMutations(roomId);
  const taskControls = useChatRoomTaskControls(roomId);
  const routineOps = useChatRoomRoutineMutations(roomId);
  const { mutate: markRead } = useMarkChatRoomRead(roomId);
  const [dialog, setDialog] = useState<RoomDialog>("none");
  const routinesQuery = useQuery({
    ...chatRoomRoutinesOptions(wsId, roomId),
    enabled: !!wsId && !!roomId && dialog === "routines",
  });

  const draftKey = `room:${roomId}`;
  const draft = useChatStore((s) => s.inputDrafts[draftKey] ?? "");
  const setInputDraft = useChatStore((s) => s.setInputDraft);
  const clearInputDraft = useChatStore((s) => s.clearInputDraft);
  const storedDraftUploads = useChatStore(
    (s) => s.inputDraftAttachments[draftKey] ?? EMPTY_DRAFT_UPLOADS,
  );
  const uploadBinding = useMemo(() => draftUploadBinding(draftKey), [draftKey]);
  const uploadEditorRef = useRef<ContentEditorRef | null>(null);
  const {
    uploads: draftUploads,
    attachments: draftAttachments,
    handleUpload,
    removeUpload: removeDraftUpload,
    retryUpload,
    canRetryUpload,
    gate: uploadGate,
    storageRefusal,
    dismissStorageRefusal,
  } = useCoordinatedUploads(
    uploadBinding,
    storedDraftUploads,
    EMPTY_UPLOAD_CTX,
    INERT_UPLOAD_GATE,
    uploadEditorRef,
    { attachmentTray: true },
  );
  const uploading = uploadGate.uploading;
  const { isDragOver, dropZoneProps } = useFileDropZone({
    onDrop: (files) => {
      for (const file of files) void handleUpload(file);
    },
  });

  const [replyTo, setReplyTo] = useState<ChatRoomMessage | null>(null);
  const [olderMessages, setOlderMessages] = useState<ChatRoomMessage[]>([]);
  const previousLatestRef = useRef<ChatRoomMessage[]>([]);
  const [olderHasMore, setOlderHasMore] = useState<boolean | null>(null);
  const [loadingOlder, setLoadingOlder] = useState(false);
  const loadingOlderRef = useRef(false);
  const olderScrollAnchorRef = useRef<{ scrollHeight: number; scrollTop: number } | null>(null);
  const messages = useMemo(() => {
    const latest = messagesQuery.data?.messages ?? [];
    if (olderMessages.length === 0) return latest;
    const byId = new Map<string, ChatRoomMessage>();
    for (const m of olderMessages) byId.set(m.id, m);
    for (const m of latest) byId.set(m.id, m);
    return [...byId.values()].sort((a, b) => a.sequence - b.sequence);
  }, [messagesQuery.data?.messages, olderMessages]);
  const hasOlderMessages = olderHasMore ?? messagesQuery.data?.has_more ?? false;
  // When new messages arrive, the fixed latest-window query drops its oldest
  // row. Keep that row (and any previously loaded history) in memory so a long
  // room never develops a gap at the window boundary.
  useEffect(() => {
    const latest = messagesQuery.data?.messages ?? [];
    if (latest.length === 0) return;
    const previous = previousLatestRef.current;
    previousLatestRef.current = latest;
    if (previous.length === 0) return;
    const latestIds = new Set(latest.map((m) => m.id));
    const dropped = previous.filter((m) => !latestIds.has(m.id));
    if (dropped.length === 0) return;
    setOlderMessages((prev) => {
      const byId = new Map(prev.map((m) => [m.id, m]));
      for (const m of dropped) byId.set(m.id, m);
      return [...byId.values()].sort((a, b) => a.sequence - b.sequence);
    });
  }, [messagesQuery.data?.messages]);
  const messageById = useMemo(
    () => new Map(messages.map((message) => [message.id, message])),
    [messages],
  );
  const [editingTitle, setEditingTitle] = useState(false);
  const [confirmAction, setConfirmAction] = useState<ConfirmAction | null>(null);
  const [newMemory, setNewMemory] = useState("");
  const [editingMemoryId, setEditingMemoryId] = useState<string | null>(null);
  const [editingMemoryText, setEditingMemoryText] = useState("");
  const [settingsTitle, setSettingsTitle] = useState("");
  const [settingsInstructions, setSettingsInstructions] = useState("");
  const [settingsProjectId, setSettingsProjectId] = useState("");
  const [addAgentId, setAddAgentId] = useState("");
  const listRef = useRef<HTMLDivElement>(null);
  const contentRef = useRef<HTMLDivElement>(null);
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const stickToBottomRef = useRef(true);
  const forceScrollRef = useRef(false);
  const lastProgrammaticScrollTopRef = useRef<number | null>(null);
  const lastMarkedSequenceRef = useRef(0);
  const [searchQ, setSearchQ] = useState("");
  const [searchSender, setSearchSender] = useState("all");
  const [searchKind, setSearchKind] = useState("all");
  const [searchFrom, setSearchFrom] = useState("");
  const [searchTo, setSearchTo] = useState("");
  const [searchTaskId, setSearchTaskId] = useState("");
  const [searchResults, setSearchResults] = useState<ChatRoomMessageSearchResult[]>([]);
  const [searchHasMore, setSearchHasMore] = useState(false);
  const [searchNextBefore, setSearchNextBefore] = useState<number | undefined>(undefined);
  const [searchLoading, setSearchLoading] = useState(false);
  const [searchRan, setSearchRan] = useState(false);
  const [highlightMessageId, setHighlightMessageId] = useState<string | null>(null);
  const [editingRoutineId, setEditingRoutineId] = useState<string | null>(null);
  const [routineName, setRoutineName] = useState("");
  const [routineInstruction, setRoutineInstruction] = useState("");
  const [routineScheduleType, setRoutineScheduleType] = useState<"interval" | "cron">("interval");
  const [routineCron, setRoutineCron] = useState("0 9 * * *");
  const [routineInterval, setRoutineInterval] = useState("300");
  const [routineTimezone, setRoutineTimezone] = useState("UTC");
  const [routineTargetMode, setRoutineTargetMode] = useState<"route" | "members">("route");
  const [routineAgents, setRoutineAgents] = useState<string[]>([]);
  const [routineMaxRuns, setRoutineMaxRuns] = useState("");
  const [routineMaxRunsPerDay, setRoutineMaxRunsPerDay] = useState("");
  const [routineMissedPolicy, setRoutineMissedPolicy] = useState<"skip" | "catch_up">("skip");
  const [routineRuns, setRoutineRuns] = useState<Record<string, ChatRoomRoutineRun[]>>({});

  const pinToBottom = useCallback((el: HTMLElement | null) => {
    if (!el || el.clientHeight <= 0 || el.scrollHeight <= 0) return false;
    const target = Math.max(0, el.scrollHeight - el.clientHeight);
    if (Math.abs(el.scrollTop - target) > 1) el.scrollTop = target;
    lastProgrammaticScrollTopRef.current = el.scrollTop;
    return true;
  }, []);

  useEffect(() => {
    if (!room) return;
    setSettingsTitle(room.title);
    setSettingsInstructions(room.instructions ?? "");
    setSettingsProjectId(room.project_id ?? "");
    // eslint-disable-next-line react-hooks/exhaustive-deps -- only reset when the room identity/fields change
  }, [room?.id, room?.title, room?.instructions, room?.project_id]);

  useLayoutEffect(() => {
    stickToBottomRef.current = true;
    forceScrollRef.current = false;
    lastProgrammaticScrollTopRef.current = null;
    loadingOlderRef.current = false;
    olderScrollAnchorRef.current = null;
  }, [roomId]);

  useEffect(() => {
    lastMarkedSequenceRef.current = 0;
    setDialog("none");
    setEditingTitle(false);
    setConfirmAction(null);
    setReplyTo(null);
    setOlderMessages([]);
    previousLatestRef.current = [];
    setOlderHasMore(null);
    setLoadingOlder(false);
    setSearchQ("");
    setSearchSender("all");
    setSearchKind("all");
    setSearchFrom("");
    setSearchTo("");
    setSearchTaskId("");
    setSearchResults([]);
    setSearchHasMore(false);
    setSearchNextBefore(undefined);
    setSearchRan(false);
    setHighlightMessageId(null);
    setEditingRoutineId(null);
    setRoutineRuns({});
  }, [roomId]);

  useLayoutEffect(() => {
    const anchor = olderScrollAnchorRef.current;
    const el = listRef.current;
    if (!anchor || !el) return;
    olderScrollAnchorRef.current = null;
    el.scrollTop = el.scrollHeight - anchor.scrollHeight + anchor.scrollTop;
    lastProgrammaticScrollTopRef.current = el.scrollTop;
  }, [olderMessages]);

  // Entering, refreshing or switching rooms must land at the live end even
  // when messages resolve before the room body (and the scroller) mounts.
  // Pin during layout, re-aim for two frames, and retry while the scroller is
  // absent or has zero height; ResizeObserver takes over after that.
  useLayoutEffect(() => {
    if (!stickToBottomRef.current && !forceScrollRef.current) return;
    let cancelled = false;
    let frame = 0;
    let attempts = 0;
    const tick = () => {
      if (cancelled) return;
      if (!stickToBottomRef.current && !forceScrollRef.current) return;
      const pinned = pinToBottom(listRef.current);
      attempts += 1;
      if (pinned && forceScrollRef.current) forceScrollRef.current = false;
      if (attempts < 3 || (!pinned && attempts < 12)) {
        frame = requestAnimationFrame(tick);
      }
    };
    tick();
    return () => {
      cancelled = true;
      if (frame) cancelAnimationFrame(frame);
    };
  }, [roomId, room?.id, messages, pinToBottom]);

  // Images, Markdown blocks, live task rows and a resizing composer change
  // either the content height or the scroller's own height without changing
  // messages.length. Follow those changes only while the reader has not
  // scrolled away from the live end.
  useLayoutEffect(() => {
    const el = listRef.current;
    const content = contentRef.current;
    if (!el || !content || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => {
      if (!stickToBottomRef.current && !forceScrollRef.current) return;
      const pinned = pinToBottom(el);
      if (pinned && forceScrollRef.current) forceScrollRef.current = false;
    });
    observer.observe(el);
    observer.observe(content);
    return () => observer.disconnect();
  }, [roomId, room?.id, pinToBottom]);

  useEffect(() => {
    if (!room) return;
    const sequence = messagesQuery.data?.next_sequence ?? room.next_sequence;
    if (sequence <= 0) return;
    if (lastMarkedSequenceRef.current >= sequence) return;
    lastMarkedSequenceRef.current = sequence;
    markRead(sequence);
  }, [room, messagesQuery.data?.next_sequence, markRead]);

  useEffect(() => {
    if (!highlightMessageId) return;
    const el = document.getElementById(`room-message-${highlightMessageId}`);
    if (el) {
      stickToBottomRef.current = false;
      forceScrollRef.current = false;
      el.scrollIntoView({ behavior: "smooth", block: "center" });
    }
  }, [highlightMessageId, messages]);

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
  const approvalById = useMemo(() => {
    const map = new Map<string, ChatRoomApproval>();
    for (const a of room?.approvals ?? []) map.set(a.id, a);
    return map;
  }, [room?.approvals]);
  const activeTasks = useMemo(
    () => (room?.tasks ?? []).filter((t) => ["queued", "running", "paused"].includes(t.state)),
    [room?.tasks],
  );
  const persistedMessageIds = useMemo(
    () => new Set(messages.map((m) => m.id)),
    [messages],
  );
  const persistedTaskIds = useMemo(() => {
    const set = new Set<string>();
    for (const m of messages) {
      if (m.task_id) set.add(m.task_id);
    }
    return set;
  }, [messages]);
  // Room tasks that are in flight and have not yet written their final room
  // message. Once the persisted reply (task_id = agent task id) lands, the
  // live row disappears so the same answer is never shown twice.
  const liveTasks = useMemo(
    () =>
      activeTasks
        .filter(
          (task) =>
            (task.state === "queued" || task.state === "running") &&
            !(task.agent_task_id && persistedTaskIds.has(task.agent_task_id)) &&
            !(task.result_message_id && persistedMessageIds.has(task.result_message_id)),
        )
        .sort((a, b) => Date.parse(a.created_at) - Date.parse(b.created_at)),
    [activeTasks, persistedTaskIds, persistedMessageIds],
  );
  const availableToAdd = agents.filter(
    (a) => !a.archived_at && !memberById.has(a.id),
  );
  const linkedProject = projects.find((p) => p.id === room?.project_id);

  const messageSenderName = (m: ChatRoomMessage) => {
    if (m.sender_type === "member") {
      return currentUserName?.trim() || t(($) => $.room.messages.you);
    }
    if (m.sender_type === "system") return t(($) => $.room.messages.system);
    return memberName(m.sender_id);
  };

  const handleReply = (message: ChatRoomMessage) => {
    setReplyTo(message);
    textareaRef.current?.focus();
  };

  const handleLoadOlder = useCallback(async () => {
    const oldest = messages[0];
    if (loadingOlderRef.current || !hasOlderMessages || !oldest) return;
    loadingOlderRef.current = true;
    setLoadingOlder(true);
    const el = listRef.current;
    if (el) {
      olderScrollAnchorRef.current = { scrollHeight: el.scrollHeight, scrollTop: el.scrollTop };
    }
    const stickBeforeLoadingOlder = stickToBottomRef.current;
    // Loading older history is an explicit upward navigation; keep the anchor
    // restored in layout below instead of following new content downward.
    stickToBottomRef.current = false;
    forceScrollRef.current = false;
    const oldestSequence = oldest.sequence;
    try {
      const res = await api.listChatRoomMessages(roomId, {
        before_sequence: oldestSequence,
        limit: 50,
      });
      if (res.messages.length > 0) {
        setOlderMessages((prev) => {
          const byId = new Map(prev.map((m) => [m.id, m]));
          for (const m of res.messages) byId.set(m.id, m);
          return [...byId.values()].sort((a, b) => a.sequence - b.sequence);
        });
      } else {
        stickToBottomRef.current = stickBeforeLoadingOlder;
      }
      setOlderHasMore(res.has_more);
    } catch {
      olderScrollAnchorRef.current = null;
      stickToBottomRef.current = stickBeforeLoadingOlder;
      toastError(undefined, t(($) => $.room.messages.load_older_failed));
    } finally {
      loadingOlderRef.current = false;
      setLoadingOlder(false);
    }
  }, [hasOlderMessages, messages, roomId, t]);

  const attachPastedFiles = (event: ClipboardEvent<HTMLTextAreaElement>) => {
    const files: File[] = Array.from(event.clipboardData?.files ?? []);
    if (files.length === 0) {
      for (const item of Array.from(event.clipboardData?.items ?? [])) {
        if (item.kind !== "file") continue;
        const file = item.getAsFile();
        if (file) files.push(file);
      }
    }
    if (files.length === 0) return;
    event.preventDefault();
    for (const file of files) void handleUpload(file);
  };

  const handleSend = async () => {
    const content = draft.trim();
    const attachmentIds = draftAttachments.map((attachment) => attachment.id);
    if ((!content && attachmentIds.length === 0) || uploading) return;
    const repliedTo = replyTo;
    const previousUploads = draftUploads;
    forceScrollRef.current = true;
    clearInputDraft(draftKey);
    try {
      await sendMessage.mutateAsync({
        content,
        replyToMessageId: repliedTo?.id,
        attachmentIds: attachmentIds.length > 0 ? attachmentIds : undefined,
      });
      setReplyTo(null);
    } catch (err) {
      forceScrollRef.current = false;
      toastError(err, t(($) => $.room.messages.send_failed));
      setInputDraft(draftKey, content);
      if (previousUploads.length > 0) {
        useChatStore.getState().setInputDraftAttachments(draftKey, previousUploads);
      }
    }
  };

  const handleRenameTitle = async (value: string) => {
    setEditingTitle(false);
    const title = value.trim();
    if (!title || title === room?.title) return;
    try {
      await updateRoom.mutateAsync({ title });
      toast.success(t(($) => $.room.list.rename_success));
    } catch (err) {
      toastError(err, t(($) => $.room.list.rename_failed));
    }
  };

  const handleSaveSettings = async () => {
    if (!settingsTitle.trim()) {
      toast.error(t(($) => $.room.settings.title_required));
      return;
    }
    try {
      await updateRoom.mutateAsync({
        title: settingsTitle.trim(),
        instructions: settingsInstructions,
      });
      toast.success(t(($) => $.room.settings.save_success));
      setDialog("none");
    } catch (err) {
      toastError(err, t(($) => $.room.settings.save_failed));
    }
  };

  const handleSaveProject = async () => {
    try {
      await updateRoom.mutateAsync({
        project_id: settingsProjectId || null,
        clear_project: !settingsProjectId,
      });
      toast.success(t(($) => $.room.settings.save_success));
      setDialog("none");
    } catch (err) {
      toastError(err, t(($) => $.room.settings.save_failed));
    }
  };

  const handleProjectChange = async (projectId: string | null) => {
    if ((room?.project_id ?? null) === projectId) return;
    try {
      await updateRoom.mutateAsync({
        project_id: projectId,
        clear_project: !projectId,
      });
      setSettingsProjectId(projectId ?? "");
    } catch (err) {
      toastError(err, t(($) => $.room.settings.save_failed));
    }
  };

  const handleStopAll = async () => {
    try {
      const res = await taskControls.stopAll.mutateAsync();
      toast.success(t(($) => $.room.view.stop_all_success, { count: res.stopped }));
    } catch (err) {
      toastError(err, t(($) => $.room.view.stop_all_failed));
    }
  };

  const handleStopTask = async (taskId: string) => {
    try {
      await taskControls.stop.mutateAsync(taskId);
    } catch (err) {
      toastError(err, t(($) => $.room.tasks.stop_failed));
    }
  };

  const handleReassignTask = async (taskId: string, agentId: string) => {
    try {
      await taskControls.reassign.mutateAsync({ taskId, agentId });
      toast.success(
        t(($) => $.room.tasks.reassign_success, {
          name: memberName(agentId),
        }),
      );
    } catch (err) {
      toastError(err, t(($) => $.room.tasks.reassign_failed));
    }
  };

  const handleAddMemory = async () => {
    const text = newMemory.trim();
    if (!text) return;
    if (charCount(text) > memoryMaxChars) {
      toast.error(t(($) => $.room.memories.too_long, { max: memoryMaxChars }));
      return;
    }
    if (memories.length >= memoryLimit) {
      toast.error(t(($) => $.room.memories.limit_reached, { limit: memoryLimit }));
      return;
    }
    try {
      await memoryOps.create.mutateAsync(text);
      setNewMemory("");
    } catch (err) {
      toastError(err, t(($) => $.room.memories.create_failed));
    }
  };

  const handleSaveMemory = async (memoryId: string) => {
    const text = editingMemoryText.trim();
    if (!text) return;
    if (charCount(text) > memoryMaxChars) {
      toast.error(t(($) => $.room.memories.too_long, { max: memoryMaxChars }));
      return;
    }
    try {
      await memoryOps.update.mutateAsync({ id: memoryId, text });
      setEditingMemoryId(null);
    } catch (err) {
      toastError(err, t(($) => $.room.memories.save_failed));
    }
  };

  const runConfirmAction = async () => {
    const action = confirmAction;
    setConfirmAction(null);
    if (!action) return;
    if (action.kind === "remove-member") {
      try {
        await memberOps.remove.mutateAsync(action.agentId);
      } catch (err) {
        toastError(err, t(($) => $.room.members.remove_failed));
      }
      return;
    }
    if (action.kind === "delete-memory") {
      try {
        await memoryOps.remove.mutateAsync(action.memoryId);
      } catch (err) {
        toastError(err, t(($) => $.room.memories.delete_failed));
      }
      return;
    }
    if (action.kind === "clear-memories") {
      try {
        await memoryOps.clear.mutateAsync();
        toast.success(t(($) => $.room.memories.clear_success));
      } catch (err) {
        toastError(err, t(($) => $.room.memories.clear_failed));
      }
      return;
    }
    if (action.kind === "delete-room") {
      try {
        await deleteRoom.mutateAsync(roomId);
        onDeleted?.();
      } catch (err) {
        toastError(err, t(($) => $.room.settings.delete_failed));
      }
    }
  };

  const runSearch = async (append = false) => {
    if (searchLoading) return;
    if (append && (!searchHasMore || !searchNextBefore)) return;
    setSearchLoading(true);
    try {
      const fromIso = searchFrom
        ? new Date(`${searchFrom}T00:00:00`).toISOString()
        : undefined;
      const toIso = searchTo
        ? new Date(`${searchTo}T23:59:59.999`).toISOString()
        : undefined;
      const res = await api.searchChatRoomMessages(roomId, {
        q: searchQ.trim() || undefined,
        sender: searchSender !== "all" ? searchSender : undefined,
        kind: searchKind !== "all" ? searchKind : undefined,
        task_id: searchTaskId.trim() || undefined,
        from: fromIso,
        to: toIso,
        limit: 30,
        before_sequence: append ? searchNextBefore : undefined,
      });
      setSearchResults((prev) => (append ? [...prev, ...res.results] : res.results));
      setSearchHasMore(res.has_more);
      setSearchNextBefore(res.next_before_sequence);
      setSearchRan(true);
    } catch (err) {
      toastError(err, t(($) => $.room.search.failed));
    } finally {
      setSearchLoading(false);
    }
  };

  const handleJumpToMessage = async (message: ChatRoomMessageSearchResult) => {
    setDialog("none");
    if (!messages.some((m) => m.id === message.id)) {
      try {
        // Fill forward from the target all the way to the latest message so
        // the loaded window stays contiguous (no gap between target and live
        // window) and "load older" keeps working from the new oldest message.
        let cursor = Math.max(0, message.sequence - 1);
        const collected: ChatRoomMessage[] = [];
        for (let page = 0; page < 25; page += 1) {
          const res = await api.listChatRoomMessages(roomId, {
            after_sequence: cursor,
            limit: 200,
          });
          if (res.messages.length === 0) break;
          collected.push(...res.messages);
          const last = res.messages[res.messages.length - 1]!;
          cursor = last.sequence;
          if (!res.has_more) break;
        }
        setOlderMessages((prev) => {
          const byId = new Map(prev.map((m) => [m.id, m]));
          for (const m of collected) byId.set(m.id, m);
          if (!byId.has(message.id)) byId.set(message.id, message);
          return [...byId.values()].sort((a, b) => a.sequence - b.sequence);
        });
      } catch {
        // Still attempt to highlight an in-memory message below.
      }
    }
    setHighlightMessageId(message.id);
    window.setTimeout(() => {
      setHighlightMessageId((current) => (current === message.id ? null : current));
    }, 3000);
  };

  const resetRoutineForm = () => {
    setEditingRoutineId(null);
    setRoutineName("");
    setRoutineInstruction("");
    setRoutineScheduleType("interval");
    setRoutineCron("0 9 * * *");
    setRoutineInterval("300");
    setRoutineTimezone(routinesQuery.data?.default_timezone ?? "UTC");
    setRoutineTargetMode("route");
    setRoutineAgents([]);
    setRoutineMaxRuns("");
    setRoutineMaxRunsPerDay("");
    setRoutineMissedPolicy("skip");
  };

  const startEditRoutine = (routine: ChatRoomRoutine) => {
    setEditingRoutineId(routine.id);
    setRoutineName(routine.name);
    setRoutineInstruction(routine.instruction);
    setRoutineScheduleType(routine.schedule_type === "cron" ? "cron" : "interval");
    setRoutineCron(routine.cron_expression ?? "0 9 * * *");
    setRoutineInterval(String(routine.interval_seconds ?? 300));
    setRoutineTimezone(routine.timezone || "UTC");
    setRoutineTargetMode(routine.target_mode === "members" ? "members" : "route");
    setRoutineAgents(routine.target_agent_ids ?? []);
    setRoutineMaxRuns(routine.max_runs ? String(routine.max_runs) : "");
    setRoutineMaxRunsPerDay(routine.max_runs_per_day ? String(routine.max_runs_per_day) : "");
    setRoutineMissedPolicy(routine.missed_policy === "catch_up" ? "catch_up" : "skip");
  };

  const handleSaveRoutine = async () => {
    if (!routineInstruction.trim()) {
      toast.error(t(($) => $.room.routines.instruction_required));
      return;
    }
    const payload = {
      name: routineName.trim() || undefined,
      instruction: routineInstruction.trim(),
      schedule_type: routineScheduleType,
      ...(routineScheduleType === "cron"
        ? { cron_expression: routineCron.trim() }
        : { interval_seconds: Number(routineInterval) }),
      timezone: routineTimezone.trim() || "UTC",
      target_mode: routineTargetMode,
      target_agent_ids: routineTargetMode === "members" ? routineAgents : [],
      max_runs: routineMaxRuns.trim() ? Number(routineMaxRuns) : null,
      max_runs_per_day: routineMaxRunsPerDay.trim() ? Number(routineMaxRunsPerDay) : null,
      missed_policy: routineMissedPolicy,
    };
    try {
      if (editingRoutineId) {
        await routineOps.update.mutateAsync({ routineId: editingRoutineId, data: payload });
        toast.success(t(($) => $.room.routines.update_success));
      } else {
        await routineOps.create.mutateAsync(payload as Parameters<typeof api.createChatRoomRoutine>[1]);
        toast.success(t(($) => $.room.routines.create_success));
      }
      resetRoutineForm();
    } catch (err) {
      toastError(err, t(($) => $.room.routines.save_failed));
    }
  };

  const handleToggleRoutine = async (routine: ChatRoomRoutine) => {
    try {
      if (routine.status === "active") {
        await routineOps.pause.mutateAsync(routine.id);
      } else {
        await routineOps.resume.mutateAsync(routine.id);
      }
    } catch (err) {
      toastError(err, t(($) => $.room.routines.toggle_failed));
    }
  };

  const handleDeleteRoutine = async (routine: ChatRoomRoutine) => {
    try {
      await routineOps.remove.mutateAsync(routine.id);
      toast.success(t(($) => $.room.routines.delete_success));
    } catch (err) {
      toastError(err, t(($) => $.room.routines.delete_failed));
    }
  };

  const handleLoadRoutineRuns = async (routineId: string) => {
    if (routineRuns[routineId]) {
      setRoutineRuns((prev) => {
        const next = { ...prev };
        delete next[routineId];
        return next;
      });
      return;
    }
    try {
      const runs = await api.listChatRoomRoutineRuns(roomId, routineId);
      setRoutineRuns((prev) => ({ ...prev, [routineId]: runs }));
    } catch (err) {
      toastError(err, t(($) => $.room.routines.runs_failed));
    }
  };

  if (!room) {
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-3 px-4 text-center text-body text-muted-foreground">
        {roomQuery.isLoading ? (
          <>
            <Spinner className="size-5" />
            <span>{t(($) => $.room.view.loading)}</span>
          </>
        ) : (
          <>
            <span>{t(($) => $.room.view.not_found)}</span>
            {onBack && (
              <Button variant="outline" size="sm" onClick={onBack}>
                {t(($) => $.room.view.back_to_list)}
              </Button>
            )}
          </>
        )}
      </div>
    );
  }

  const newMemoryChars = charCount(newMemory.trim());
  const editingMemoryChars = charCount(editingMemoryText.trim());
  const confirmCopy =
    confirmAction?.kind === "remove-member"
      ? {
          title: t(($) => $.room.members.remove_title),
          description: t(($) => $.room.members.remove_description, {
            name: confirmAction.name,
          }),
          action: t(($) => $.room.members.confirm),
          cancel: t(($) => $.room.members.cancel),
        }
      : confirmAction?.kind === "delete-memory"
        ? {
            title: t(($) => $.room.memories.delete_title),
            description: t(($) => $.room.memories.delete_description),
            action: t(($) => $.room.memories.confirm),
            cancel: t(($) => $.room.memories.cancel),
          }
        : confirmAction?.kind === "clear-memories"
          ? {
              title: t(($) => $.room.memories.clear_title),
              description: t(($) => $.room.memories.clear_description),
              action: t(($) => $.room.memories.clear),
              cancel: t(($) => $.room.memories.cancel),
            }
          : confirmAction?.kind === "delete-room"
            ? {
                title: t(($) => $.room.settings.delete_title),
                description: t(($) => $.room.settings.delete_description, {
                  title: room.title,
                }),
                action: t(($) => $.room.settings.delete),
                cancel: t(($) => $.room.settings.cancel),
              }
            : null;

  const headerTitle = editingTitle ? (
    <div className="min-w-0 max-w-96 flex-1">
      <SessionRenameInput
        initialValue={room.title}
        ariaLabel={t(($) => $.room.header.rename)}
        onSubmit={(value) => void handleRenameTitle(value)}
        onCancel={() => setEditingTitle(false)}
      />
    </div>
  ) : (
    <TooltipHint label={t(($) => $.room.header.rename)}>
      <button
        type="button"
        onClick={() => setEditingTitle(true)}
        className="min-w-0 truncate text-left text-body font-medium text-foreground outline-none hover:text-foreground/80 focus-visible:text-foreground/80"
      >
        {room.title}
      </button>
    </TooltipHint>
  );

  return (
    <div className="flex min-h-0 flex-1 flex-col @container">
      <BreadcrumbHeader
        leading={leading ?? false}
        segments={[]}
        leaf={
          <div className="flex min-w-0 items-center gap-1.5">
            <ChatRoomAvatar room={room} squad={squad} size="sm" />
            {headerTitle}
          </div>
        }
        actions={
          <div className="flex items-center gap-1">
            <IconButton
              label={t(($) => $.room.search.open)}
              tooltipSide="bottom"
              className="text-muted-foreground"
              onClick={() => setDialog("search")}
            >
              <Search className="h-4 w-4" />
            </IconButton>
            <DropdownMenu>
            <DropdownMenuTrigger
              render={
                <IconButton
                  label={tCommon(($) => $.more_actions)}
                  tooltipSide="bottom"
                  className="text-muted-foreground"
                />
              }
            >
              <MoreHorizontal className="h-4 w-4" />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-auto">
              <DropdownMenuItem onClick={() => setEditingTitle(true)}>
                <Pencil className="h-4 w-4" />
                {t(($) => $.room.header.rename)}
              </DropdownMenuItem>
              <DropdownMenuSeparator />
              <DropdownMenuItem onClick={() => setDialog("members")}>
                <Users className="h-4 w-4" />
                {t(($) => $.room.menu.members)}
              </DropdownMenuItem>
              <DropdownMenuItem onClick={() => setDialog("memories")}>
                <Brain className="h-4 w-4" />
                {t(($) => $.room.menu.memories)}
              </DropdownMenuItem>
              <DropdownMenuItem onClick={() => setDialog("routines")}>
                <Clock className="h-4 w-4" />
                {t(($) => $.room.menu.routines)}
              </DropdownMenuItem>
              <DropdownMenuItem onClick={() => setDialog("settings")}>
                <Settings2 className="h-4 w-4" />
                {t(($) => $.room.menu.settings)}
              </DropdownMenuItem>
              <DropdownMenuItem onClick={() => setDialog("project")}>
                <FolderKanban className="h-4 w-4" />
                {t(($) => $.room.menu.project)}
              </DropdownMenuItem>
              {activeTasks.length > 0 && (
                <>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem onClick={() => setDialog("tasks")}>
                    <Clock className="h-4 w-4" />
                    {t(($) => $.room.tasks.heading)}
                  </DropdownMenuItem>
                  <DropdownMenuItem
                    disabled={taskControls.stopAll.isPending}
                    onClick={() => void handleStopAll()}
                  >
                    <Square className="h-4 w-4" />
                    {t(($) => $.room.menu.stop_all)}
                  </DropdownMenuItem>
                </>
              )}
              <DropdownMenuSeparator />
              <DropdownMenuItem
                variant="destructive"
                onClick={() => setConfirmAction({ kind: "delete-room" })}
              >
                <Trash2 className="h-4 w-4" />
                {t(($) => $.room.menu.delete)}
              </DropdownMenuItem>
            </DropdownMenuContent>
            </DropdownMenu>
          </div>
        }
      />

      <div
        ref={listRef}
        data-testid="room-message-list"
        onScroll={handleMessageListScroll}
        style={{ overflowAnchor: "none" }}
        className={cn("min-h-0 flex-1 overflow-y-auto", CHAT_GUTTER)}
      >
        <div ref={contentRef} className={cn(CHAT_COLUMN, "space-y-4 py-4")}>
          {hasOlderMessages && (
            <div className="flex justify-center">
              <Button
                variant="ghost"
                size="sm"
                disabled={loadingOlder}
                onClick={() => void handleLoadOlder()}
              >
                {loadingOlder
                  ? t(($) => $.room.messages.load_older_loading)
                  : t(($) => $.room.messages.load_older)}
              </Button>
            </div>
          )}
          {messages.length === 0 && liveTasks.length === 0 && (
            <p className="mx-auto max-w-md py-10 text-center text-body text-muted-foreground">
              {t(($) => $.room.messages.empty)}
            </p>
          )}
          {messages.map((m) => (
            <RoomMessageRow
              key={m.id}
              message={m}
              room={room}
              memberName={memberName}
              currentUserName={currentUserName}
              locale={locale}
              senderNameFor={messageSenderName}
              replyToMessage={
                m.reply_to_message_id ? messageById.get(m.reply_to_message_id) : undefined
              }
              onReply={handleReply}
              highlighted={highlightMessageId === m.id}
              approval={
                m.metadata?.approval_id
                  ? approvalById.get(String(m.metadata.approval_id))
                  : undefined
              }
              approving={taskControls.approve.isPending}
              rejecting={taskControls.reject.isPending}
              onApprove={async (id) => {
                try {
                  await taskControls.approve.mutateAsync(id);
                } catch (err) {
                  toastError(err, t(($) => $.room.approvals.approve_failed));
                }
              }}
              onReject={async (id) => {
                try {
                  await taskControls.reject.mutateAsync(id);
                } catch (err) {
                  toastError(err, t(($) => $.room.approvals.reject_failed));
                }
              }}
            />
          ))}
          {liveTasks.map((task) => (
            <LiveTaskMessageRow
              key={`live:${task.id}`}
              taskId={task.agent_task_id}
              createdAt={task.created_at}
              status={task.state}
              agentId={task.owner_agent_id}
              agentName={memberName(task.owner_agent_id)}
              isLeader={task.owner_agent_id === room.lead_agent_id}
              timeLabel={timeLabel(task.created_at, locale)}
            />
          ))}
        </div>
      </div>

      <div className={cn(CHAT_GUTTER, "relative z-10 pb-3 pt-0")}>
        <div className={CHAT_COLUMN}>
          <div className="relative">
            <div
              {...dropZoneProps}
              className="relative rounded-lg border border-surface-border bg-surface transition-[border-color,box-shadow] focus-within:border-brand focus-within:ring-2 focus-within:ring-ring/20"
            >
              {isDragOver && <FileDropOverlay />}
              {replyTo && (
                <div
                  data-testid="room-reply-preview"
                  className="flex items-start gap-2 border-b border-surface-border px-3 py-2"
                >
                  <CornerUpLeft className="mt-0.5 size-3.5 shrink-0 text-muted-foreground" aria-hidden="true" />
                  <div className="min-w-0 flex-1">
                    <div className="text-micro font-medium text-foreground/80">
                      {t(($) => $.room.composer.reply_to, {
                        name: messageSenderName(replyTo),
                      })}
                    </div>
                    <div className="truncate text-caption text-muted-foreground">
                      {replyTo.content.trim() ||
                        replyTo.attachments?.map((a) => a.filename).join("、") ||
                        t(($) => $.room.messages.quoted_unavailable)}
                    </div>
                  </div>
                  <IconButton
                    label={t(($) => $.room.composer.reply_cancel)}
                    size="icon-xs"
                    onClick={() => setReplyTo(null)}
                  >
                    <X />
                  </IconButton>
                </div>
              )}
              {draftUploads.length > 0 && (
                <ChatAttachmentTray
                  uploads={draftUploads}
                  canRetry={canRetryUpload}
                  onRemove={(upload) => removeDraftUpload(upload.clientUploadId)}
                  onRetry={(upload) => retryUpload(upload.clientUploadId)}
                />
              )}
              <textarea
                ref={textareaRef}
                aria-label={t(($) => $.room.composer.input_aria)}
                className="min-h-16 w-full resize-none bg-transparent px-3 py-2 text-body outline-none placeholder:text-muted-foreground"
                placeholder={t(($) => $.room.composer.placeholder)}
                value={draft}
                onPaste={attachPastedFiles}
                onChange={(e) => setInputDraft(draftKey, e.target.value)}
                onKeyDown={(e) => {
                  if (isImeComposing(e)) return;
                  if (e.key === "Enter" && !e.shiftKey) {
                    e.preventDefault();
                    void handleSend();
                  }
                }}
              />
              {storageRefusal && (
                <StorageLimitNotice
                  refusal={storageRefusal}
                  onDismiss={dismissStorageRefusal}
                  className="mx-2 mb-1"
                />
              )}
              <div className="flex items-center justify-between gap-2 px-2 pb-2">
                <div className="flex items-center gap-1">
                  <ChatAddMenu
                    onSelectFile={(file) => void handleUpload(file)}
                    projects={projects}
                    projectId={room.project_id ?? null}
                    onSelectProject={(projectId) => void handleProjectChange(projectId)}
                  />
                </div>
                <Button
                  size="sm"
                  disabled={
                    (!draft.trim() && draftAttachments.length === 0) ||
                    sendMessage.isPending ||
                    uploading
                  }
                  onClick={() => void handleSend()}
                >
                  {t(($) => $.room.composer.send)}
                </Button>
              </div>
            </div>
          </div>
        </div>
      </div>

      <Dialog
        open={dialog === "members"}
        onOpenChange={(open) => {
          if (!open) setDialog("none");
        }}
      >
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>{t(($) => $.room.menu.members)}</DialogTitle>
            <DialogDescription>{t(($) => $.room.members.sync_hint)}</DialogDescription>
          </DialogHeader>
          <div className="max-h-[55vh] space-y-2 overflow-y-auto pr-1">
            {(room.members ?? []).map((m) => (
              <div
                key={m.agent_id}
                className="flex items-center justify-between gap-2 rounded-lg border border-surface-border bg-surface-raised px-2.5 py-2"
              >
                <div className="flex min-w-0 items-center gap-2">
                  <ActorAvatar
                    actorType="agent"
                    actorId={m.agent_id}
                    name={m.name}
                    size="sm"
                    profileLink={false}
                  />
                  <span className="truncate font-medium">
                    {m.name ?? m.agent_id.slice(0, 8)}
                  </span>
                  <span className="rounded-sm bg-muted px-1.5 py-0.5 text-micro text-muted-foreground">
                    {m.role === "leader"
                      ? t(($) => $.room.members.leader)
                      : t(($) => $.room.members.member)}
                  </span>
                  {m.archived && (
                    <span className="rounded-sm bg-muted px-1.5 py-0.5 text-micro text-muted-foreground">
                      {t(($) => $.room.members.archived)}
                    </span>
                  )}
                </div>
                {m.role !== "leader" && (
                  <Button
                    variant="ghost"
                    size="sm"
                    className="text-muted-foreground hover:text-destructive"
                    disabled={memberOps.remove.isPending}
                    onClick={() =>
                      setConfirmAction({
                        kind: "remove-member",
                        agentId: m.agent_id,
                        name: m.name ?? m.agent_id.slice(0, 8),
                      })
                    }
                  >
                    <Trash2 className="size-3.5" />
                    {t(($) => $.room.members.remove)}
                  </Button>
                )}
              </div>
            ))}
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <select
              aria-label={t(($) => $.room.members.add_aria)}
              className={cn(roomSelectClassName, "w-auto min-w-40 flex-1 sm:flex-none")}
              value={addAgentId}
              disabled={availableToAdd.length === 0 || memberOps.add.isPending}
              onChange={(e) => setAddAgentId(e.target.value)}
            >
              <option value="">
                {availableToAdd.length === 0
                  ? t(($) => $.room.members.add_none)
                  : t(($) => $.room.members.add_placeholder)}
              </option>
              {availableToAdd.map((a) => (
                <option key={a.id} value={a.id}>
                  {a.name}
                </option>
              ))}
            </select>
            <Button
              size="sm"
              disabled={!addAgentId || memberOps.add.isPending}
              onClick={async () => {
                try {
                  await memberOps.add.mutateAsync(addAgentId);
                  setAddAgentId("");
                  toast.success(t(($) => $.room.members.add_success));
                } catch (err) {
                  toastError(err, t(($) => $.room.members.add_failed));
                }
              }}
            >
              {t(($) => $.room.members.add_action)}
            </Button>
            <Button
              variant="outline"
              size="sm"
              disabled={!room.squad_id || memberOps.sync.isPending}
              onClick={async () => {
                try {
                  await memberOps.sync.mutateAsync();
                  toast.success(t(($) => $.room.members.sync_success));
                } catch (err) {
                  toastError(err, t(($) => $.room.members.sync_failed));
                }
              }}
            >
              <RefreshCw
                className={cn(
                  "size-3.5",
                  memberOps.sync.isPending && "animate-spin motion-reduce:animate-none",
                )}
              />
              {t(($) => $.room.members.sync)}
            </Button>
          </div>
        </DialogContent>
      </Dialog>

      <Dialog
        open={dialog === "memories"}
        onOpenChange={(open) => {
          if (!open) setDialog("none");
        }}
      >
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>{t(($) => $.room.menu.memories)}</DialogTitle>
            <DialogDescription>
              {t(($) => $.room.memories.count, {
                count: memories.length,
                limit: memoryLimit,
                max: memoryMaxChars,
              })}
              <span className="mt-1 block">
                {t(($) => $.room.memories.layers_summary, {
                  essential: memoryEssentialCount,
                  searchable: memorySearchableCount,
                  used: memoryEssentialUsedBytes,
                  budget: memoryEssentialBudgetBytes,
                })}
              </span>
            </DialogDescription>
          </DialogHeader>
          <div className="flex flex-wrap gap-2">
            <Input
              aria-label={t(($) => $.room.memories.add_aria)}
              className="min-w-40 flex-1"
              placeholder={t(($) => $.room.memories.add_placeholder, {
                max: memoryMaxChars,
              })}
              maxLength={memoryMaxChars}
              value={newMemory}
              onChange={(e) => setNewMemory(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter" && !isImeComposing(e)) {
                  e.preventDefault();
                  void handleAddMemory();
                }
              }}
            />
            <Button
              size="sm"
              disabled={
                !newMemory.trim() ||
                newMemoryChars > memoryMaxChars ||
                memories.length >= memoryLimit ||
                memoryOps.create.isPending
              }
              onClick={() => void handleAddMemory()}
            >
              {t(($) => $.room.memories.add_action)}
            </Button>
            <Button
              variant="outline"
              size="sm"
              disabled={memories.length === 0 || memoryOps.clear.isPending}
              onClick={() => setConfirmAction({ kind: "clear-memories" })}
            >
              {t(($) => $.room.memories.clear)}
            </Button>
          </div>
          {newMemoryChars > memoryMaxChars && (
            <p className="text-micro text-destructive">
              {t(($) => $.room.memories.over_by, {
                count: newMemoryChars - memoryMaxChars,
              })}
            </p>
          )}
          <div className="max-h-[50vh] space-y-2 overflow-y-auto pr-1">
            {memories.length === 0 && (
              <p className="text-caption text-muted-foreground">
                {t(($) => $.room.memories.empty)}
              </p>
            )}
            {memories.map((m) => (
              <div
                key={m.id}
                className="rounded-lg border border-surface-border bg-surface-raised px-2.5 py-2"
              >
                {editingMemoryId === m.id ? (
                  <div className="space-y-1.5">
                    <div className="flex flex-wrap gap-2">
                      <Input
                        aria-label={t(($) => $.room.memories.edit_aria)}
                        className="min-w-40 flex-1"
                        maxLength={memoryMaxChars}
                        value={editingMemoryText}
                        onChange={(e) => setEditingMemoryText(e.target.value)}
                        onKeyDown={(e) => {
                          if (isImeComposing(e)) return;
                          if (e.key === "Enter") {
                            e.preventDefault();
                            void handleSaveMemory(m.id);
                          }
                          if (e.key === "Escape") setEditingMemoryId(null);
                        }}
                      />
                      <Button
                        size="sm"
                        disabled={
                          !editingMemoryText.trim() ||
                          editingMemoryChars > memoryMaxChars ||
                          memoryOps.update.isPending
                        }
                        onClick={() => void handleSaveMemory(m.id)}
                      >
                        {t(($) => $.room.memories.save)}
                      </Button>
                      <Button
                        variant="ghost"
                        size="sm"
                        onClick={() => setEditingMemoryId(null)}
                      >
                        {t(($) => $.room.memories.cancel)}
                      </Button>
                    </div>
                    {editingMemoryChars > memoryMaxChars && (
                      <p className="text-micro text-destructive">
                        {t(($) => $.room.memories.over_by, {
                          count: editingMemoryChars - memoryMaxChars,
                        })}
                      </p>
                    )}
                  </div>
                ) : (
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0">
                      <p className="whitespace-pre-wrap break-words text-body">{m.text}</p>
                      <div className="mt-1 flex flex-wrap items-center gap-1.5">
                        <span
                          className={
                            m.layer === "searchable"
                              ? "rounded bg-muted px-1.5 py-0.5 text-micro font-medium text-muted-foreground"
                              : "rounded bg-primary/10 px-1.5 py-0.5 text-micro font-medium text-primary"
                          }
                        >
                          {m.layer === "searchable"
                            ? t(($) => $.room.memories.layer_searchable)
                            : t(($) => $.room.memories.layer_essential)}
                        </span>
                        <span className="text-micro text-muted-foreground">
                          {m.origin === "manual" || m.protected
                            ? t(($) => $.room.memories.origin_manual)
                            : t(($) => $.room.memories.origin_auto)}
                        </span>
                      </div>
                    </div>
                    <div className="flex shrink-0 gap-1">
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        aria-label={t(($) => $.room.memories.edit_action_aria)}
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
                        aria-label={t(($) => $.room.memories.delete_action_aria)}
                        disabled={memoryOps.remove.isPending}
                        onClick={() =>
                          setConfirmAction({ kind: "delete-memory", memoryId: m.id })
                        }
                      >
                        <Trash2 className="size-3.5" />
                      </Button>
                    </div>
                  </div>
                )}
              </div>
            ))}
          </div>
        </DialogContent>
      </Dialog>

      <Dialog
        open={dialog === "settings"}
        onOpenChange={(open) => {
          if (!open) setDialog("none");
        }}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{t(($) => $.room.menu.settings)}</DialogTitle>
            <DialogDescription className="sr-only">
              {t(($) => $.room.menu.settings)}
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-3">
            <div className="space-y-1.5">
              <label
                htmlFor="chat-room-settings-title"
                className="block text-caption font-medium"
              >
                {t(($) => $.room.settings.title_label)}
              </label>
              <Input
                id="chat-room-settings-title"
                aria-label={t(($) => $.room.settings.title_aria)}
                value={settingsTitle}
                onChange={(e) => setSettingsTitle(e.target.value)}
              />
            </div>
            <div className="space-y-1.5">
              <label
                htmlFor="chat-room-settings-instructions"
                className="block text-caption font-medium"
              >
                {t(($) => $.room.settings.instructions_label)}
              </label>
              <Textarea
                id="chat-room-settings-instructions"
                aria-label={t(($) => $.room.settings.instructions_aria)}
                className="min-h-20"
                value={settingsInstructions}
                onChange={(e) => setSettingsInstructions(e.target.value)}
              />
            </div>
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setDialog("none")}>
              {t(($) => $.room.settings.cancel)}
            </Button>
            <Button
              disabled={!settingsTitle.trim() || updateRoom.isPending}
              onClick={() => void handleSaveSettings()}
            >
              {t(($) => $.room.settings.save)}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog
        open={dialog === "project"}
        onOpenChange={(open) => {
          if (!open) setDialog("none");
        }}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{t(($) => $.room.menu.project)}</DialogTitle>
            <DialogDescription className="sr-only">
              {t(($) => $.room.settings.project_label)}
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-2">
            <label
              htmlFor="chat-room-settings-project"
              className="block text-caption font-medium"
            >
              {t(($) => $.room.settings.project_label)}
            </label>
            <select
              id="chat-room-settings-project"
              aria-label={t(($) => $.room.settings.project_aria)}
              className={roomSelectClassName}
              value={settingsProjectId}
              onChange={(e) => setSettingsProjectId(e.target.value)}
            >
              <option value="">{t(($) => $.room.settings.project_none)}</option>
              {projects.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.title}
                </option>
              ))}
            </select>
            {linkedProject && (
              <p className="text-caption text-muted-foreground">{linkedProject.title}</p>
            )}
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setDialog("none")}>
              {t(($) => $.room.settings.cancel)}
            </Button>
            <Button
              disabled={updateRoom.isPending}
              onClick={() => void handleSaveProject()}
            >
              {t(($) => $.room.settings.save)}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog
        open={dialog === "tasks"}
        onOpenChange={(open) => {
          if (!open) setDialog("none");
        }}
      >
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>{t(($) => $.room.tasks.heading)}</DialogTitle>
            <DialogDescription className="sr-only">
              {t(($) => $.room.tasks.heading)}
            </DialogDescription>
          </DialogHeader>
          <div className="max-h-[55vh] space-y-2 overflow-y-auto pr-1">
            {activeTasks.map((task) => {
              const isPaused = task.state === "paused";
              const stateLabel = isPaused
                ? t(($) => $.room.tasks.paused)
                : task.state === "queued"
                  ? t(($) => $.room.tasks.queued)
                  : t(($) => $.room.tasks.running);
              const targets = (room.members ?? []).filter(
                (m) => m.agent_id !== task.owner_agent_id,
              );
              return (
                <div
                  key={task.id}
                  className="space-y-2 rounded-lg border border-surface-border bg-surface-raised px-2.5 py-2"
                >
                  <div className="flex min-w-0 items-center gap-2">
                    <ActorAvatar
                      actorType="agent"
                      actorId={task.owner_agent_id}
                      name={memberName(task.owner_agent_id)}
                      size="sm"
                      profileLink={false}
                    />
                    <span className="min-w-0 truncate text-body font-medium">
                      {memberName(task.owner_agent_id)}
                    </span>
                    <span className="ml-auto shrink-0 text-micro text-muted-foreground">
                      {stateLabel}
                    </span>
                  </div>
                  {task.instruction ? (
                    <p className="whitespace-pre-wrap break-words text-caption text-muted-foreground">
                      {task.instruction}
                    </p>
                  ) : null}
                  {task.wait_reason ? (
                    <p className="text-micro text-muted-foreground">{task.wait_reason}</p>
                  ) : null}
                  <div className="flex flex-wrap items-center gap-2">
                    <Button
                      variant="outline"
                      size="sm"
                      disabled={taskControls.stop.isPending}
                      onClick={() => void handleStopTask(task.id)}
                    >
                      <Square className="size-3" aria-hidden="true" />
                      {t(($) => $.room.tasks.stop)}
                    </Button>
                    {!isPaused && targets.length > 0 && (
                      <select
                        aria-label={t(($) => $.room.tasks.more_aria)}
                        className={cn(roomSelectClassName, "w-auto min-w-36 flex-1")}
                        defaultValue=""
                        disabled={taskControls.reassign.isPending}
                        onChange={(e) => {
                          const agentId = e.target.value;
                          e.currentTarget.value = "";
                          if (agentId) void handleReassignTask(task.id, agentId);
                        }}
                      >
                        <option value="">{t(($) => $.room.tasks.more_aria)}</option>
                        {targets.map((m) => (
                          <option key={m.agent_id} value={m.agent_id}>
                            {t(($) => $.room.tasks.reassign_to, {
                              name: m.name ?? m.agent_id.slice(0, 8),
                            })}
                          </option>
                        ))}
                      </select>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setDialog("none")}>
              {t(($) => $.room.settings.cancel)}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog
        open={dialog === "search"}
        onOpenChange={(open) => {
          if (!open) setDialog("none");
        }}
      >
        <DialogContent className="sm:max-w-2xl">
          <DialogHeader>
            <DialogTitle>{t(($) => $.room.search.title)}</DialogTitle>
            <DialogDescription>{t(($) => $.room.search.description)}</DialogDescription>
          </DialogHeader>
          <div className="space-y-3">
            <div className="flex gap-2">
              <Input
                data-testid="room-search-input"
                aria-label={t(($) => $.room.search.input_aria)}
                placeholder={t(($) => $.room.search.placeholder)}
                value={searchQ}
                onChange={(e) => setSearchQ(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && !isImeComposing(e)) {
                    e.preventDefault();
                    void runSearch(false);
                  }
                }}
              />
              <Button disabled={searchLoading} onClick={() => void runSearch(false)}>
                {searchLoading ? t(($) => $.room.search.searching) : t(($) => $.room.search.action)}
              </Button>
            </div>
            <div className="grid grid-cols-2 gap-2 sm:grid-cols-5">
              <select
                aria-label={t(($) => $.room.search.sender_label)}
                className={cn(roomSelectClassName, "w-full")}
                value={searchSender}
                onChange={(e) => setSearchSender(e.target.value)}
              >
                <option value="all">{t(($) => $.room.search.sender_all)}</option>
                <option value="member">{t(($) => $.room.search.sender_member)}</option>
                <option value="system">{t(($) => $.room.search.sender_system)}</option>
                {(room.members ?? []).map((m) => (
                  <option key={m.agent_id} value={m.agent_id}>
                    {m.name ?? m.agent_id.slice(0, 8)}
                  </option>
                ))}
              </select>
              <select
                aria-label={t(($) => $.room.search.kind_label)}
                className={cn(roomSelectClassName, "w-full")}
                value={searchKind}
                onChange={(e) => setSearchKind(e.target.value)}
              >
                <option value="all">{t(($) => $.room.search.kind_all)}</option>
                <option value="chat">{t(($) => $.room.search.kind_chat)}</option>
                <option value="assignment">{t(($) => $.room.search.kind_assignment)}</option>
                <option value="reply">{t(($) => $.room.search.kind_reply)}</option>
                <option value="result">{t(($) => $.room.search.kind_result)}</option>
                <option value="system">{t(($) => $.room.search.kind_system)}</option>
                <option value="approval">{t(($) => $.room.search.kind_approval)}</option>
              </select>
              <Input
                aria-label={t(($) => $.room.search.task_label)}
                placeholder={t(($) => $.room.search.task_placeholder)}
                value={searchTaskId}
                onChange={(e) => setSearchTaskId(e.target.value)}
              />
              <Input
                type="date"
                aria-label={t(($) => $.room.search.from_label)}
                value={searchFrom}
                onChange={(e) => setSearchFrom(e.target.value)}
              />
              <Input
                type="date"
                aria-label={t(($) => $.room.search.to_label)}
                value={searchTo}
                onChange={(e) => setSearchTo(e.target.value)}
              />
            </div>
            <div className="max-h-[48vh] space-y-2 overflow-y-auto pr-1">
              {searchRan && searchResults.length === 0 && (
                <p className="py-6 text-center text-caption text-muted-foreground">
                  {t(($) => $.room.search.empty)}
                </p>
              )}
              {searchResults.map((result) => (
                <button
                  key={result.id}
                  type="button"
                  data-testid={`room-search-result-${result.id}`}
                  onClick={() => void handleJumpToMessage(result)}
                  className="block w-full rounded-lg border border-surface-border bg-surface-raised px-3 py-2 text-left hover:border-brand/50"
                >
                  <div className="flex items-center gap-2 text-micro text-muted-foreground">
                    <span className="font-medium text-foreground/80">
                      {result.sender_type === "member"
                        ? currentUserName?.trim() || t(($) => $.room.search.sender_member)
                        : result.sender_type === "system"
                          ? result.sender_name || t(($) => $.room.search.sender_system)
                          : result.sender_name || memberName(result.sender_id)}
                    </span>
                    <span>#{result.sequence}</span>
                    <span className="ml-auto">{timeLabel(result.created_at, locale)}</span>
                  </div>
                  <p className="mt-1 break-words text-caption text-foreground">
                    <HighlightedText text={result.snippet || result.content} query={searchQ} />
                  </p>
                </button>
              ))}
              {searchHasMore && (
                <div className="flex justify-center">
                  <Button variant="ghost" size="sm" disabled={searchLoading} onClick={() => void runSearch(true)}>
                    {t(($) => $.room.search.load_more)}
                  </Button>
                </div>
              )}
            </div>
          </div>
        </DialogContent>
      </Dialog>

      <Dialog
        open={dialog === "routines"}
        onOpenChange={(open) => {
          if (!open) setDialog("none");
        }}
      >
        <DialogContent className="sm:max-w-2xl">
          <DialogHeader>
            <DialogTitle>{t(($) => $.room.routines.title)}</DialogTitle>
            <DialogDescription>{t(($) => $.room.routines.description)}</DialogDescription>
          </DialogHeader>
          <div className="max-h-[68vh] space-y-3 overflow-y-auto pr-1">
            <div className="space-y-2 rounded-lg border border-surface-border bg-surface-raised p-3">
              <div className="text-caption font-medium">
                {editingRoutineId ? t(($) => $.room.routines.edit_title) : t(($) => $.room.routines.create_title)}
              </div>
              <div className="grid gap-2 sm:grid-cols-2">
                <Input
                  aria-label={t(($) => $.room.routines.name_label)}
                  placeholder={t(($) => $.room.routines.name_placeholder)}
                  value={routineName}
                  onChange={(e) => setRoutineName(e.target.value)}
                />
                <Input
                  aria-label={t(($) => $.room.routines.timezone_label)}
                  placeholder={t(($) => $.room.routines.timezone_placeholder)}
                  value={routineTimezone}
                  onChange={(e) => setRoutineTimezone(e.target.value)}
                />
              </div>
              <Textarea
                aria-label={t(($) => $.room.routines.instruction_label)}
                placeholder={t(($) => $.room.routines.instruction_placeholder)}
                className="min-h-16"
                value={routineInstruction}
                onChange={(e) => setRoutineInstruction(e.target.value)}
              />
              <div className="grid gap-2 sm:grid-cols-3">
                <select
                  aria-label={t(($) => $.room.routines.schedule_label)}
                  className={cn(roomSelectClassName, "w-full")}
                  value={routineScheduleType}
                  onChange={(e) => setRoutineScheduleType(e.target.value === "cron" ? "cron" : "interval")}
                >
                  <option value="interval">{t(($) => $.room.routines.schedule_interval)}</option>
                  <option value="cron">{t(($) => $.room.routines.schedule_cron)}</option>
                </select>
                {routineScheduleType === "cron" ? (
                  <Input
                    aria-label={t(($) => $.room.routines.cron_label)}
                    placeholder="0 9 * * *"
                    value={routineCron}
                    onChange={(e) => setRoutineCron(e.target.value)}
                  />
                ) : (
                  <Input
                    type="number"
                    min={180}
                    aria-label={t(($) => $.room.routines.interval_label)}
                    value={routineInterval}
                    onChange={(e) => setRoutineInterval(e.target.value)}
                  />
                )}
                <select
                  aria-label={t(($) => $.room.routines.missed_label)}
                  className={cn(roomSelectClassName, "w-full")}
                  value={routineMissedPolicy}
                  onChange={(e) => setRoutineMissedPolicy(e.target.value === "catch_up" ? "catch_up" : "skip")}
                >
                  <option value="skip">{t(($) => $.room.routines.missed_skip)}</option>
                  <option value="catch_up">{t(($) => $.room.routines.missed_catch_up)}</option>
                </select>
              </div>
              <div className="grid gap-2 sm:grid-cols-3">
                <select
                  aria-label={t(($) => $.room.routines.target_label)}
                  className={cn(roomSelectClassName, "w-full")}
                  value={routineTargetMode}
                  onChange={(e) => setRoutineTargetMode(e.target.value === "members" ? "members" : "route")}
                >
                  <option value="route">{t(($) => $.room.routines.target_route)}</option>
                  <option value="members">{t(($) => $.room.routines.target_members)}</option>
                </select>
                <Input
                  type="number"
                  min={1}
                  aria-label={t(($) => $.room.routines.max_runs_label)}
                  placeholder={t(($) => $.room.routines.max_runs_placeholder)}
                  value={routineMaxRuns}
                  onChange={(e) => setRoutineMaxRuns(e.target.value)}
                />
                <Input
                  type="number"
                  min={1}
                  aria-label={t(($) => $.room.routines.max_per_day_label)}
                  placeholder={t(($) => $.room.routines.max_per_day_placeholder)}
                  value={routineMaxRunsPerDay}
                  onChange={(e) => setRoutineMaxRunsPerDay(e.target.value)}
                />
              </div>
              {routineTargetMode === "members" && (
                <div className="flex flex-wrap gap-2">
                  {(room.members ?? []).map((m) => {
                    const checked = routineAgents.includes(m.agent_id);
                    return (
                      <label key={m.agent_id} className="flex items-center gap-1.5 text-caption">
                        <input
                          type="checkbox"
                          checked={checked}
                          onChange={(e) =>
                            setRoutineAgents((prev) =>
                              e.target.checked
                                ? [...prev, m.agent_id]
                                : prev.filter((id) => id !== m.agent_id),
                            )
                          }
                        />
                        {m.name ?? m.agent_id.slice(0, 8)}
                      </label>
                    );
                  })}
                </div>
              )}
              <div className="flex justify-end gap-2">
                {editingRoutineId && (
                  <Button variant="outline" size="sm" onClick={resetRoutineForm}>
                    {t(($) => $.room.routines.cancel)}
                  </Button>
                )}
                <Button size="sm" onClick={() => void handleSaveRoutine()}>
                  <Plus className="size-3" />
                  {editingRoutineId ? t(($) => $.room.routines.save) : t(($) => $.room.routines.create_action)}
                </Button>
              </div>
            </div>

            {(routinesQuery.data?.routines ?? []).length === 0 && (
              <p className="py-4 text-center text-caption text-muted-foreground">
                {t(($) => $.room.routines.empty)}
              </p>
            )}
            {(routinesQuery.data?.routines ?? []).map((routine) => (
              <div
                key={routine.id}
                data-testid={`room-routine-${routine.id}`}
                className="space-y-2 rounded-lg border border-surface-border bg-surface px-3 py-2"
              >
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-medium">{routine.name}</span>
                  <span className="rounded-sm bg-muted px-1.5 py-0.5 text-micro text-muted-foreground">
                    {routine.status === "active"
                      ? t(($) => $.room.routines.status_active)
                      : t(($) => $.room.routines.status_paused)}
                  </span>
                  <span className="text-micro text-muted-foreground">
                    {routine.schedule_type === "cron"
                      ? `${routine.cron_expression} · ${routine.timezone}`
                      : t(($) => $.room.routines.every_seconds, {
                          seconds: routine.interval_seconds ?? 0,
                        })}
                  </span>
                </div>
                <p className="whitespace-pre-wrap break-words text-caption text-muted-foreground">
                  {routine.instruction}
                </p>
                <div className="flex flex-wrap items-center gap-1.5 text-micro text-muted-foreground">
                  <span>
                    {routine.target_mode === "members"
                      ? t(($) => $.room.routines.target_summary_members, {
                          names: (routine.target_agent_ids ?? [])
                            .map((id) => memberName(id))
                            .join("、"),
                        })
                      : t(($) => $.room.routines.target_summary_route)}
                  </span>
                  {routine.next_run_at && (
                    <span>
                      {t(($) => $.room.routines.next_run, { time: routine.next_run_at })}
                    </span>
                  )}
                  <span>{t(($) => $.room.routines.run_count, { count: routine.run_count })}</span>
                  {routine.max_runs ? (
                    <span>
                      {t(($) => $.room.routines.max_runs_summary, { count: routine.max_runs })}
                    </span>
                  ) : null}
                  {routine.max_runs_per_day ? (
                    <span>
                      {t(($) => $.room.routines.max_per_day_summary, {
                        count: routine.max_runs_per_day,
                      })}
                    </span>
                  ) : null}
                  <span>
                    {routine.missed_policy === "catch_up"
                      ? t(($) => $.room.routines.missed_summary_catch_up)
                      : t(($) => $.room.routines.missed_summary_skip)}
                  </span>
                </div>
                <div className="flex flex-wrap gap-1.5">
                  <Button variant="outline" size="sm" onClick={() => void handleToggleRoutine(routine)}>
                    {routine.status === "active" ? (
                      <>
                        <Pause className="size-3" />
                        {t(($) => $.room.routines.pause)}
                      </>
                    ) : (
                      <>
                        <Play className="size-3" />
                        {t(($) => $.room.routines.resume)}
                      </>
                    )}
                  </Button>
                  <Button variant="outline" size="sm" onClick={() => startEditRoutine(routine)}>
                    <Pencil className="size-3" />
                    {t(($) => $.room.routines.edit)}
                  </Button>
                  <Button variant="outline" size="sm" onClick={() => void handleLoadRoutineRuns(routine.id)}>
                    <RefreshCw className="size-3" />
                    {t(($) => $.room.routines.runs)}
                  </Button>
                  <Button variant="ghost" size="sm" onClick={() => void handleDeleteRoutine(routine)}>
                    <Trash2 className="size-3" />
                    {t(($) => $.room.routines.delete)}
                  </Button>
                </div>
                {routineRuns[routine.id] && (
                  <div className="space-y-1 rounded-md bg-muted/50 p-2 text-micro">
                    {routineRuns[routine.id]!.length === 0 && (
                      <div>{t(($) => $.room.routines.no_runs)}</div>
                    )}
                    {routineRuns[routine.id]!.map((run) => (
                      <div key={run.id} className="flex flex-wrap gap-2">
                        <span>{run.planned_at}</span>
                        <span>{run.status}</span>
                        <span>
                          {t(($) => $.room.routines.run_tasks, { count: run.task_count })}
                        </span>
                        {run.error && <span>{run.error}</span>}
                      </div>
                    ))}
                  </div>
                )}
              </div>
            ))}
          </div>
        </DialogContent>
      </Dialog>

      <AlertDialog
        open={!!confirmAction}
        onOpenChange={(open) => {
          if (!open) setConfirmAction(null);
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{confirmCopy?.title}</AlertDialogTitle>
            <AlertDialogDescription>{confirmCopy?.description}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{confirmCopy?.cancel}</AlertDialogCancel>
            <AlertDialogAction variant="destructive" onClick={() => void runConfirmAction()}>
              {confirmCopy?.action}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );

  function handleMessageListScroll() {
    const el = listRef.current;
    if (!el) return;
    // Our own bottom pins can be followed by async content growth before the
    // scroll event is delivered; that event still reports the old target.
    // Do not mistake it for the reader scrolling away from the live end.
    const programmatic = lastProgrammaticScrollTopRef.current;
    if (programmatic !== null && Math.abs(el.scrollTop - programmatic) <= 1) {
      return;
    }
    lastProgrammaticScrollTopRef.current = null;
    stickToBottomRef.current =
      el.scrollHeight - el.scrollTop - el.clientHeight <= ROOM_BOTTOM_STICK_THRESHOLD;
    if (!stickToBottomRef.current) forceScrollRef.current = false;
    if (el.scrollTop <= 60 && hasOlderMessages && !loadingOlderRef.current) {
      void handleLoadOlder();
    }
  }
}

function escapeRegExp(value: string): string {
  return value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function HighlightedText({ text, query }: { text: string; query: string }) {
  const q = query.trim();
  if (!q) return <>{text}</>;
  const parts = text.split(new RegExp(`(${escapeRegExp(q)})`, "ig"));
  return (
    <>
      {parts.map((part, index) =>
        part.toLowerCase() === q.toLowerCase() ? (
          <mark key={index} className="rounded bg-warning/30 px-0.5 text-foreground">
            {part}
          </mark>
        ) : (
          <span key={index}>{part}</span>
        ),
      )}
    </>
  );
}

function RoomMessageQuote({
  message,
  quoted,
  senderNameFor,
}: {
  message: ChatRoomMessage;
  quoted?: ChatRoomMessage;
  senderNameFor: (message: ChatRoomMessage) => string;
}) {
  const { t } = useT("chat");
  const content =
    quoted?.content.trim() ||
    quoted?.attachments?.map((attachment) => attachment.filename).join("、") ||
    t(($) => $.room.messages.quoted_unavailable);
  const canJump = !!quoted && typeof document !== "undefined";
  return (
    <div
      data-testid="room-quoted-message"
      onClick={
        canJump
          ? () =>
              document
                .getElementById(`room-message-${message.reply_to_message_id}`)
                ?.scrollIntoView({ behavior: "smooth", block: "center" })
          : undefined
      }
      className="mb-1.5 max-w-full rounded-md border-l-2 border-brand/50 bg-background/50 px-2 py-1 text-caption text-muted-foreground"
    >
      <div className="truncate text-micro font-medium text-foreground/70">
        {quoted
          ? senderNameFor(quoted)
          : t(($) => $.room.messages.quoted_unavailable)}
      </div>
      <div className="line-clamp-2 break-words">{content}</div>
    </div>
  );
}

function RoomMessageActions({
  message,
  onReply,
}: {
  message: ChatRoomMessage;
  onReply: (message: ChatRoomMessage) => void;
}) {
  const { t } = useT("chat");
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  useEffect(() => {
    return () => {
      if (timerRef.current) clearTimeout(timerRef.current);
    };
  }, []);
  const copyContent = message.content.trim();
  const handleCopy = async () => {
    if (await copyText(copyContent)) {
      setCopied(true);
      if (timerRef.current) clearTimeout(timerRef.current);
      timerRef.current = setTimeout(() => setCopied(false), 2000);
      toast.success(t(($) => $.message_list.copied_toast));
    } else {
      toast.error(t(($) => $.message_list.copy_failed_toast));
    }
  };
  return (
    <div className="flex items-center gap-0.5 opacity-100 transition-opacity md:opacity-0 md:group-hover/room-msg:opacity-100 md:group-focus-within/room-msg:opacity-100">
      {copyContent.length > 0 && (
        <Button
          type="button"
          variant="ghost"
          size="icon-xs"
          className="text-muted-foreground hover:text-foreground"
          aria-label={t(($) => $.message_list.copy_action)}
          title={t(($) => $.message_list.copy_action)}
          onClick={() => void handleCopy()}
        >
          <CopyCheckIcon copied={copied} />
        </Button>
      )}
      <Button
        type="button"
        variant="ghost"
        size="icon-xs"
        className="text-muted-foreground hover:text-foreground"
        aria-label={t(($) => $.room.messages.reply_action)}
        title={t(($) => $.room.messages.reply_action)}
        onClick={() => onReply(message)}
      >
        <CornerUpLeft />
      </Button>
    </div>
  );
}

function RoomMessageRow({
  message,
  room,
  memberName,
  currentUserName,
  locale,
  senderNameFor,
  replyToMessage,
  onReply,
  highlighted,
  approval,
  approving,
  rejecting,
  onApprove,
  onReject,
}: {
  message: ChatRoomMessage;
  room: { members?: { agent_id: string; name?: string; role: string }[]; lead_agent_id: string };
  memberName: (id?: string) => string;
  currentUserName?: string;
  locale: string;
  senderNameFor: (message: ChatRoomMessage) => string;
  replyToMessage?: ChatRoomMessage;
  onReply: (message: ChatRoomMessage) => void;
  highlighted?: boolean;
  approval?: ChatRoomApproval;
  approving?: boolean;
  rejecting?: boolean;
  onApprove: (id: string) => void;
  onReject: (id: string) => void;
}) {
  const { t } = useT("chat");

  if (message.message_kind === "approval") {
    return (
      <div className="mx-auto w-full max-w-xl rounded-lg border border-warning/30 bg-warning/10 px-3 py-2.5 text-caption">
        <div className="flex items-center gap-1.5 font-medium text-foreground">
          <TriangleAlert className="size-3.5 text-warning" aria-hidden="true" />
          {t(($) => $.room.approvals.needs_confirmation)}
        </div>
        <p className="mt-1 whitespace-pre-wrap text-body">{message.content}</p>
        {approval && approval.status === "pending" && (
          <div className="mt-2 flex gap-2">
            <Button size="sm" disabled={approving} onClick={() => onApprove(approval.id)}>
              <Check className="size-3" />
              {t(($) => $.room.approvals.approve)}
            </Button>
            <Button
              variant="outline"
              size="sm"
              disabled={rejecting}
              onClick={() => onReject(approval.id)}
            >
              {t(($) => $.room.approvals.reject)}
            </Button>
          </div>
        )}
        {approval && approval.status !== "pending" && (
          <div className="mt-1 text-micro text-muted-foreground">
            {approval.status === "approved"
              ? t(($) => $.room.approvals.approved)
              : t(($) => $.room.approvals.rejected)}
          </div>
        )}
      </div>
    );
  }
  if (message.message_kind === "routine") {
    const routineName =
      typeof message.metadata?.routine_name === "string" ? message.metadata.routine_name : "";
    return (
      <div
        id={`room-message-${message.id}`}
        data-testid={`room-message-${message.id}`}
        className={cn(
          "mx-auto w-full max-w-xl rounded-lg border border-brand/30 bg-brand/5 px-3 py-2.5 text-caption",
          highlighted && "ring-2 ring-brand ring-offset-2 ring-offset-background",
        )}
      >
        <div className="flex items-center gap-1.5 text-micro font-medium text-foreground/80">
          <Clock className="size-3.5 text-brand" aria-hidden="true" />
          {t(($) => $.room.messages.routine_label)}
          {routineName ? ` · ${routineName}` : ""}
          <span className="ml-auto font-normal text-muted-foreground">
            {timeLabel(message.created_at, locale)}
          </span>
        </div>
        <p className="mt-1 whitespace-pre-wrap break-words text-body">{message.content}</p>
      </div>
    );
  }
  if (message.sender_type === "system") {
    return (
      <div
        id={`room-message-${message.id}`}
        data-testid={`room-message-${message.id}`}
        className={cn(
          "flex items-center gap-2 py-1 text-micro text-muted-foreground",
          highlighted && "rounded-md ring-2 ring-brand ring-offset-2 ring-offset-background",
        )}
      >
        <span className="h-px flex-1 bg-border" aria-hidden="true" />
        <span>
          {message.content} · {timeLabel(message.created_at, locale)}
        </span>
        <span className="h-px flex-1 bg-border" aria-hidden="true" />
      </div>
    );
  }
  const isMember = message.sender_type === "member";
  const sender = isMember
    ? currentUserName?.trim() || t(($) => $.room.messages.you)
    : memberName(message.sender_id);
  const isLeader = !isMember && message.sender_id === room.lead_agent_id;
  const hasContent = message.content.trim().length > 0;
  const hasAttachments = !!message.attachments?.length;
  if (isMember) {
    return (
      <div
        id={`room-message-${message.id}`}
        data-testid={`room-message-${message.id}`}
        className={cn(
          "group/room-msg flex flex-col items-end gap-1",
          highlighted && "rounded-lg bg-warning/10 p-1 ring-2 ring-brand",
        )}
      >
        <div className="flex items-center gap-1.5 text-micro text-muted-foreground">
          <span className="font-medium text-foreground/80">{sender}</span>
          <span>{timeLabel(message.created_at, locale)}</span>
        </div>
        <div className="min-w-0 max-w-[80%] rounded-2xl bg-muted px-3.5 py-2 text-body">
          {message.reply_to_message_id && (
            <RoomMessageQuote
              message={message}
              quoted={replyToMessage}
              senderNameFor={senderNameFor}
            />
          )}
          {hasContent && (
            <RichContent
              content={message.content}
              attachments={message.attachments}
              density="compact"
              phase="settled"
              className="leading-relaxed"
            />
          )}
          {hasAttachments && (
            <AttachmentList
              attachments={message.attachments}
              content={message.content}
              className="mt-1.5"
            />
          )}
        </div>
        <RoomMessageActions message={message} onReply={onReply} />
      </div>
    );
  }
  return (
    <div
      id={`room-message-${message.id}`}
      data-testid={`room-message-${message.id}`}
      className={cn(
        "group/room-msg flex max-w-[88%] items-start gap-2",
        highlighted && "rounded-lg bg-warning/10 p-1 ring-2 ring-brand",
      )}
    >
      <ActorAvatar
        actorType="agent"
        actorId={message.sender_id ?? ""}
        name={sender}
        size="sm"
        profileLink={false}
      />
      <div className="flex min-w-0 flex-1 flex-col items-start gap-1">
        <div className="flex items-center gap-1.5 text-micro text-muted-foreground">
          <span className="font-medium text-foreground/80">{sender}</span>
          {isLeader && (
            <span className="rounded-sm bg-muted px-1.5 py-0.5 text-micro">
              {t(($) => $.room.messages.leader)}
            </span>
          )}
          <span>{timeLabel(message.created_at, locale)}</span>
        </div>
        <div className="min-w-0 max-w-[80%] rounded-2xl border border-surface-border bg-surface-raised px-3.5 py-2 text-body">
          {message.reply_to_message_id && (
            <RoomMessageQuote
              message={message}
              quoted={replyToMessage}
              senderNameFor={senderNameFor}
            />
          )}
          {hasContent && (
            <RichContent
              content={message.content}
              attachments={message.attachments}
              density="compact"
              phase="settled"
              className="leading-relaxed"
            />
          )}
          {hasAttachments && (
            <AttachmentList
              attachments={message.attachments}
              content={message.content}
              className="mt-1.5"
            />
          )}
        </div>
        <RoomMessageActions message={message} onReply={onReply} />
      </div>
    </div>
  );
}
