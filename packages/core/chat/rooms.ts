import { queryOptions, useMutation, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import { useWorkspaceId } from "../hooks";
import type {
  ChatRoom,
  ChatRoomApproval,
  ChatRoomMemory,
  ChatRoomMessage,
  ChatRoomTask,
} from "../types";

export const chatRoomKeys = {
  all: (wsId: string) => ["chat-room", wsId] as const,
  rooms: (wsId: string) => [...chatRoomKeys.all(wsId), "rooms"] as const,
  room: (wsId: string, roomId: string) => [...chatRoomKeys.all(wsId), "room", roomId] as const,
  messages: (wsId: string, roomId: string) => [...chatRoomKeys.all(wsId), "messages", roomId] as const,
  memories: (wsId: string, roomId: string) => [...chatRoomKeys.all(wsId), "memories", roomId] as const,
};

export function chatRoomsOptions(wsId: string) {
  return queryOptions<ChatRoom[]>({
    queryKey: chatRoomKeys.rooms(wsId),
    queryFn: () => api.listChatRooms(),
    enabled: !!wsId,
    refetchInterval: 5000,
  });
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
  return queryOptions<{ messages: ChatRoomMessage[]; next_sequence: number }>({
    queryKey: chatRoomKeys.messages(wsId, roomId ?? ""),
    queryFn: async () => {
      if (!roomId) return { messages: [], next_sequence: 0 };
      return api.listChatRoomMessages(roomId, { limit: 150 });
    },
    enabled: !!wsId && !!roomId,
    refetchInterval: 2000,
  });
}

export function chatRoomMemoriesOptions(wsId: string, roomId: string | null) {
  return queryOptions<{ memories: ChatRoomMemory[]; limit: number; max_chars: number }>({
    queryKey: chatRoomKeys.memories(wsId, roomId ?? ""),
    queryFn: async () => {
      if (!roomId) return { memories: [], limit: 32, max_chars: 500 };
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
  const invalidate = useInvalidateRoom(roomId);
  return useMutation({
    mutationFn: (input: string | { content: string; replyToMessageId?: string }) =>
      typeof input === "string"
        ? api.sendChatRoomMessage(roomId, input)
        : api.sendChatRoomMessage(roomId, input.content, input.replyToMessageId),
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

export function useChatRoomMemberMutations(roomId: string) {
  const invalidate = useInvalidateRoom(roomId);
  const add = useMutation({ mutationFn: (agentId: string) => api.addChatRoomMember(roomId, agentId), onSettled: invalidate });
  const remove = useMutation({ mutationFn: (agentId: string) => api.removeChatRoomMember(roomId, agentId), onSettled: invalidate });
  const sync = useMutation({ mutationFn: () => api.syncChatRoomMembers(roomId), onSettled: invalidate });
  return { add, remove, sync };
}

export function useChatRoomMemoryMutations(roomId: string) {
  const invalidate = useInvalidateRoom(roomId);
  const create = useMutation({ mutationFn: (text: string) => api.createChatRoomMemory(roomId, text), onSettled: invalidate });
  const update = useMutation({ mutationFn: ({ id, text }: { id: string; text: string }) => api.updateChatRoomMemory(roomId, id, text), onSettled: invalidate });
  const remove = useMutation({ mutationFn: (id: string) => api.deleteChatRoomMemory(roomId, id), onSettled: invalidate });
  const clear = useMutation({ mutationFn: () => api.clearChatRoomMemories(roomId), onSettled: invalidate });
  return { create, update, remove, clear };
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

export type { ChatRoom, ChatRoomApproval, ChatRoomMemory, ChatRoomMessage, ChatRoomTask };
