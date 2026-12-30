import { queryOptions, useMutation, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import { useWorkspaceId } from "../hooks";
import { chatKeys } from "./queries";
import type {
  ChatRoom,
  ChatRoomApproval,
  ChatRoomMemory,
  ChatRoomMessage,
  ChatRoomMessageSearchResult,
  ChatRoomRoutine,
  ChatRoomRoutineRun,
  ChatRoomTask,
} from "../types";

export const chatRoomKeys = {
  all: (wsId: string) => ["chat-room", wsId] as const,
  rooms: (wsId: string) => [...chatRoomKeys.all(wsId), "rooms"] as const,
  room: (wsId: string, roomId: string) => [...chatRoomKeys.all(wsId), "room", roomId] as const,
  messages: (wsId: string, roomId: string) => [...chatRoomKeys.all(wsId), "messages", roomId] as const,
  memories: (wsId: string, roomId: string) => [...chatRoomKeys.all(wsId), "memories", roomId] as const,
  routines: (wsId: string, roomId: string) => [...chatRoomKeys.all(wsId), "routines", roomId] as const,
};

/** Kept fresh by chat:wakeup_changed; shared with the group reminder strip. */
export function chatRoomWakeupsOptions(roomId: string | null) {
  return queryOptions({
    queryKey: chatKeys.roomWakeups(roomId ?? ""),
    queryFn: () => api.listChatRoomWakeups(roomId ?? ""),
    enabled: !!roomId,
    staleTime: Infinity,
  });
}

export function chatRoomRoutinesOptions(wsId: string, roomId: string | null) {
  return queryOptions<{
    routines: import("../types").ChatRoomRoutine[];
    min_interval_seconds: number;
    default_timezone: string;
  }>({
    queryKey: chatRoomKeys.routines(wsId, roomId ?? ""),
    queryFn: async () => {
      if (!roomId) return { routines: [], min_interval_seconds: 180, default_timezone: "UTC" };
      return api.listChatRoomRoutines(roomId);
    },
    enabled: !!wsId && !!roomId,
  });
}

export function chatRoomsOptions(wsId: string) {
  return queryOptions<ChatRoom[]>({
    queryKey: chatRoomKeys.rooms(wsId),
    queryFn: () => api.listChatRooms(),
    enabled: !!wsId,
    refetchInterval: 5000,
  });
}

function roomActivityTime(room: ChatRoom): number {
  return new Date(room.last_message?.created_at ?? room.updated_at).getTime() || 0;
}

/** Pinned rooms first, then most-recent activity — mirrors sortChatSessions. */
export function sortChatRooms(rooms: ChatRoom[]): ChatRoom[] {
  return [...rooms]
    .map((room) => ({ room, activity: roomActivityTime(room) }))
    .sort((a, b) => {
      const ap = a.room.pinned ? 1 : 0;
      const bp = b.room.pinned ? 1 : 0;
      if (ap !== bp) return bp - ap;
      return b.activity - a.activity;
    })
    .map(({ room }) => room);
}

export function chatRoomDetailOptions(wsId: string, roomId: string | null) {
  return queryOptions<ChatRoom | null>({
    queryKey: chatRoomKeys.room(wsId, roomId ?? ""),
    queryFn: () => (roomId ? api.getChatRoom(roomId) : Promise.resolve(null)),
    enabled: !!wsId && !!roomId,
    refetchInterval: 4000,
  });
}

export function chatRoomMessagesOptions(wsId: string, roomId: string | null) {
  return queryOptions<{ messages: ChatRoomMessage[]; next_sequence: number; has_more: boolean }>({
    queryKey: chatRoomKeys.messages(wsId, roomId ?? ""),
    queryFn: async () => {
      if (!roomId) return { messages: [], next_sequence: 0, has_more: false };
      return api.listChatRoomMessages(roomId, { limit: 150 });
    },
    enabled: !!wsId && !!roomId,
    refetchInterval: 2000,
  });
}

export function chatRoomMemoriesOptions(wsId: string, roomId: string | null) {
  return queryOptions<{
    memories: ChatRoomMemory[];
    limit: number;
    max_chars: number;
    essential_budget_bytes: number;
    essential_used_bytes: number;
    essential_count: number;
    searchable_count: number;
    searchable_max_items: number;
    searchable_max_bytes: number;
  }>({
    queryKey: chatRoomKeys.memories(wsId, roomId ?? ""),
    queryFn: async () => {
      if (!roomId) {
        return {
          memories: [],
          limit: 32,
          max_chars: 500,
          essential_budget_bytes: 8000,
          essential_used_bytes: 0,
          essential_count: 0,
          searchable_count: 0,
          searchable_max_items: 3,
          searchable_max_bytes: 2000,
        };
      }
      return api.listChatRoomMemories(roomId);
    },
    enabled: !!wsId && !!roomId,
  });
}

function useInvalidateRoom(roomId?: string) {
  const qc = useQueryClient();
  const wsId = useWorkspaceId();
  return () => {
    if (!wsId) return;
    qc.invalidateQueries({ queryKey: chatRoomKeys.rooms(wsId) });
    if (roomId) {
      qc.invalidateQueries({ queryKey: chatRoomKeys.room(wsId, roomId) });
      qc.invalidateQueries({ queryKey: chatRoomKeys.messages(wsId, roomId) });
      qc.invalidateQueries({ queryKey: chatRoomKeys.memories(wsId, roomId) });
    }
  };
}

export function useCreateChatRoom() {
  const qc = useQueryClient();
  const wsId = useWorkspaceId();
  return useMutation({
    mutationFn: (data: { squad_id: string; title?: string; project_id?: string | null }) =>
      api.createChatRoom(data),
    onSuccess: (room) => {
      if (wsId) qc.invalidateQueries({ queryKey: chatRoomKeys.rooms(wsId) });
      return room;
    },
  });
}

export function useSendChatRoomMessage(roomId: string) {
  const qc = useQueryClient();
  const wsId = useWorkspaceId();
  const invalidate = useInvalidateRoom(roomId);
  return useMutation({
    mutationFn: (
      input: string | { content: string; replyToMessageId?: string; attachmentIds?: string[] },
    ) =>
      typeof input === "string"
        ? api.sendChatRoomMessage(roomId, input)
        : api.sendChatRoomMessage(
            roomId,
            input.content,
            input.replyToMessageId,
            input.attachmentIds,
          ),
    onSuccess: (result) => {
      if (!wsId) return;
      // SendChatRoomMessage returns immediately after persistence; patch the
      // accepted message into the cache so the sender's bubble appears without
      // waiting for a refetch. Routing outcomes arrive later via events.
      const sent = result?.message;
      if (sent) {
        qc.setQueryData<{ messages: ChatRoomMessage[]; next_sequence: number; has_more: boolean }>(
          chatRoomKeys.messages(wsId, roomId),
          (current) => {
            if (!current || current.messages.some((m) => m.id === sent.id)) return current;
            const messages = [...current.messages, sent].sort((a, b) => a.sequence - b.sequence);
            return {
              ...current,
              messages,
              next_sequence: Math.max(current.next_sequence ?? 0, sent.sequence),
            };
          },
        );
        qc.setQueryData<ChatRoom[]>(chatRoomKeys.rooms(wsId), (current) =>
          current?.map((room) =>
            room.id === roomId
              ? {
                  ...room,
                  last_message: {
                    content: sent.content,
                    sender_type: sent.sender_type,
                    sender_id: sent.sender_id,
                    created_at: sent.created_at,
                  },
                }
              : room,
          ),
        );
      }
      // The backend can still return routing=true for a short-lived async
      // route wait hint; mirror it into the caches so the list row and in-room
      // hint light up before the refetch.
      if (!result?.routing) return;
      qc.setQueryData<ChatRoom>(chatRoomKeys.room(wsId, roomId), (current) =>
        current ? { ...current, routing: true } : current,
      );
      qc.setQueryData<ChatRoom[]>(chatRoomKeys.rooms(wsId), (current) =>
        current?.map((room) => (room.id === roomId ? { ...room, routing: true } : room)),
      );
    },
    onSettled: invalidate,
  });
}

export function useUpdateChatRoom(roomId: string) {
  const invalidate = useInvalidateRoom(roomId);
  return useMutation({
    mutationFn: (data: { title?: string; instructions?: string; project_id?: string | null; clear_project?: boolean }) =>
      api.updateChatRoom(roomId, data),
    onSettled: invalidate,
  });
}

export function useDeleteChatRoom() {
  const qc = useQueryClient();
  const wsId = useWorkspaceId();
  return useMutation({
    mutationFn: (roomId: string) => api.deleteChatRoom(roomId),
    onSettled: () => {
      if (wsId) qc.invalidateQueries({ queryKey: chatRoomKeys.rooms(wsId) });
    },
  });
}

export function useSetChatRoomPinned() {
  const qc = useQueryClient();
  const wsId = useWorkspaceId();
  return useMutation({
    mutationFn: (data: { roomId: string; pinned: boolean }) =>
      api.setChatRoomPinned(data.roomId, data.pinned),
    onMutate: async ({ roomId, pinned }) => {
      if (!wsId) return {};
      await qc.cancelQueries({ queryKey: chatRoomKeys.rooms(wsId) });
      const prev = qc.getQueryData<ChatRoom[]>(chatRoomKeys.rooms(wsId));
      qc.setQueryData<ChatRoom[]>(chatRoomKeys.rooms(wsId), (old) =>
        old && sortChatRooms(old.map((room) => (room.id === roomId ? { ...room, pinned } : room))),
      );
      return { prev };
    },
    onError: (_err, _vars, ctx) => {
      if (wsId && ctx?.prev) qc.setQueryData(chatRoomKeys.rooms(wsId), ctx.prev);
    },
    onSettled: () => {
      if (wsId) qc.invalidateQueries({ queryKey: chatRoomKeys.rooms(wsId) });
    },
  });
}

export function useSetChatRoomArchived() {
  const qc = useQueryClient();
  const wsId = useWorkspaceId();
  return useMutation({
    mutationFn: (data: { roomId: string; archived: boolean }) =>
      api.setChatRoomArchived(data.roomId, data.archived),
    onMutate: async ({ roomId, archived }) => {
      if (!wsId) return {};
      await qc.cancelQueries({ queryKey: chatRoomKeys.rooms(wsId) });
      const prev = qc.getQueryData<ChatRoom[]>(chatRoomKeys.rooms(wsId));
      const nowIso = new Date().toISOString();
      qc.setQueryData<ChatRoom[]>(chatRoomKeys.rooms(wsId), (old) =>
        old &&
        sortChatRooms(
          old.map((room) =>
            room.id === roomId
              ? {
                  ...room,
                  status: archived ? "archived" : "active",
                  updated_at: nowIso,
                  ...(archived ? { unread_count: 0 } : {}),
                }
              : room,
          ),
        ),
      );
      return { prev };
    },
    onError: (_err, _vars, ctx) => {
      if (wsId && ctx?.prev) qc.setQueryData(chatRoomKeys.rooms(wsId), ctx.prev);
    },
    onSettled: (_data, _err, { roomId }) => {
      if (!wsId) return;
      qc.invalidateQueries({ queryKey: chatRoomKeys.rooms(wsId) });
      qc.invalidateQueries({ queryKey: chatRoomKeys.room(wsId, roomId) });
    },
  });
}

export function useStopAllChatRoomTasks(roomId: string) {
  const invalidate = useInvalidateRoom(roomId);
  return useMutation({
    mutationFn: () => api.stopAllChatRoomTasks(roomId),
    onSettled: invalidate,
  });
}

export function useMarkAllChatRoomsRead() {
  const qc = useQueryClient();
  const wsId = useWorkspaceId();
  return useMutation({
    mutationFn: async (roomIds: string[]) => {
      const results = await Promise.allSettled(roomIds.map((id) => api.markChatRoomRead(id)));
      const failedIds = roomIds.filter((_, i) => results[i]!.status === "rejected");
      if (failedIds.length > 0) throw new Error(`failed to mark ${failedIds.length} of ${roomIds.length} rooms read`);
    },
    onMutate: async (roomIds) => {
      if (!wsId) return {};
      await qc.cancelQueries({ queryKey: chatRoomKeys.rooms(wsId) });
      const prev = qc.getQueryData<ChatRoom[]>(chatRoomKeys.rooms(wsId));
      const ids = new Set(roomIds);
      qc.setQueryData<ChatRoom[]>(chatRoomKeys.rooms(wsId), (old) =>
        old?.map((room) => (ids.has(room.id) ? { ...room, unread_count: 0 } : room)),
      );
      return { prev };
    },
    onError: (_err, _roomIds, ctx) => {
      if (wsId && ctx?.prev) qc.setQueryData(chatRoomKeys.rooms(wsId), ctx.prev);
    },
    onSettled: () => {
      if (wsId) qc.invalidateQueries({ queryKey: chatRoomKeys.rooms(wsId) });
    },
  });
}

export function useChatRoomMemberMutations(roomId: string) {
  const invalidate = useInvalidateRoom(roomId);
  const add = useMutation({ mutationFn: (agentId: string) => api.addChatRoomMember(roomId, agentId), onSettled: invalidate });
  const remove = useMutation({ mutationFn: (agentId: string) => api.removeChatRoomMember(roomId, agentId), onSettled: invalidate });
  const sync = useMutation({ mutationFn: () => api.syncChatRoomMembers(roomId), onSettled: invalidate });
  const continueSession = useMutation({
    mutationFn: (agentId: string) => api.continueChatRoomMemberSession(roomId, agentId),
    onSettled: invalidate,
  });
  return { add, remove, sync, continueSession };
}

export function useChatRoomMemoryMutations(roomId: string) {
  const invalidate = useInvalidateRoom(roomId);
  const create = useMutation({ mutationFn: (text: string) => api.createChatRoomMemory(roomId, text), onSettled: invalidate });
  const update = useMutation({ mutationFn: ({ id, text }: { id: string; text: string }) => api.updateChatRoomMemory(roomId, id, text), onSettled: invalidate });
  const remove = useMutation({ mutationFn: (id: string) => api.deleteChatRoomMemory(roomId, id), onSettled: invalidate });
  const clear = useMutation({ mutationFn: () => api.clearChatRoomMemories(roomId), onSettled: invalidate });
  return { create, update, remove, clear };
}

export function useChatRoomRoutineMutations(roomId: string) {
  const qc = useQueryClient();
  const wsId = useWorkspaceId();
  const invalidate = () => {
    if (wsId) qc.invalidateQueries({ queryKey: chatRoomKeys.routines(wsId, roomId) });
  };
  const create = useMutation({
    mutationFn: (data: Parameters<typeof api.createChatRoomRoutine>[1]) =>
      api.createChatRoomRoutine(roomId, data),
    onSettled: invalidate,
  });
  const update = useMutation({
    mutationFn: ({ routineId, data }: { routineId: string; data: Parameters<typeof api.updateChatRoomRoutine>[2] }) =>
      api.updateChatRoomRoutine(roomId, routineId, data),
    onSettled: invalidate,
  });
  const pause = useMutation({
    mutationFn: (routineId: string) => api.pauseChatRoomRoutine(roomId, routineId),
    onSettled: invalidate,
  });
  const resume = useMutation({
    mutationFn: (routineId: string) => api.resumeChatRoomRoutine(roomId, routineId),
    onSettled: invalidate,
  });
  const remove = useMutation({
    mutationFn: (routineId: string) => api.deleteChatRoomRoutine(roomId, routineId),
    onSettled: invalidate,
  });
  return { create, update, pause, resume, remove };
}

export function useMarkChatRoomRead(roomId: string) {
  const qc = useQueryClient();
  const wsId = useWorkspaceId();
  return useMutation({
    mutationFn: (sequence?: number) => api.markChatRoomRead(roomId, sequence),
    onSettled: () => {
      if (!wsId) return;
      qc.invalidateQueries({ queryKey: chatRoomKeys.rooms(wsId) });
      qc.invalidateQueries({ queryKey: chatRoomKeys.room(wsId, roomId) });
    },
  });
}

export function useChatRoomTaskControls(roomId: string) {
  const invalidate = useInvalidateRoom(roomId);
  const stop = useMutation({ mutationFn: (taskId: string) => api.stopChatRoomTask(roomId, taskId), onSettled: invalidate });
  const stopAll = useMutation({ mutationFn: () => api.stopAllChatRoomTasks(roomId), onSettled: invalidate });
  const reassign = useMutation({
    mutationFn: ({ taskId, agentId }: { taskId: string; agentId: string }) => api.reassignChatRoomTask(roomId, taskId, agentId),
    onSettled: invalidate,
  });
  const approve = useMutation({ mutationFn: (approvalId: string) => api.approveChatRoomApproval(roomId, approvalId), onSettled: invalidate });
  const reject = useMutation({ mutationFn: (approvalId: string) => api.rejectChatRoomApproval(roomId, approvalId), onSettled: invalidate });
  return { stop, stopAll, reassign, approve, reject };
}

export type {
  ChatRoom,
  ChatRoomApproval,
  ChatRoomMemory,
  ChatRoomMessage,
  ChatRoomMessageSearchResult,
  ChatRoomRoutine,
  ChatRoomRoutineRun,
  ChatRoomTask,
};
