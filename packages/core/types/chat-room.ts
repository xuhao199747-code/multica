export interface ChatRoomMember {
  agent_id: string;
  name?: string;
  role: "leader" | "member" | string;
  archived?: boolean;
  previous_session_id?: string;
  session_continued_at?: string;
  continuation_pending?: boolean;
}

export interface ChatRoomLastMessage {
  content: string;
  sender_type: string;
  sender_id?: string;
  created_at: string;
}

export interface ChatRoomSummary {
  content: string;
  through_sequence: number;
  version: number;
  updated_at: string;
}

export interface ChatRoomTask {
  id: string;
  room_id: string;
  root_task_id: string;
  parent_task_id?: string;
  owner_agent_id: string;
  agent_task_id?: string;
  kind: string;
  state: string;
  instruction: string;
  expected_result?: string;
  requested_by_type: string;
  assignment_count: number;
  reply_count: number;
  pause_reason?: string;
  wait_reason?: string;
  /** Backing agent task status while waiting (queued / dispatched / waiting_local_directory). */
  queue_status?: string;
  /** Backing agent_task_queue lane: "room_reply" = de-taskified reply lane, else legacy shared queue. */
  lane?: string;
  result_message_id?: string;
  created_at: string;
  updated_at: string;
  completed_at?: string;
}

export interface ChatRoomApproval {
  id: string;
  room_id: string;
  task_id?: string;
  kind: string;
  status: "pending" | "approved" | "rejected" | string;
  summary: string;
  payload?: Record<string, unknown>;
  message_id?: string;
  created_at: string;
  resolved_at?: string;
}

export interface ChatRoom {
  id: string;
  workspace_id: string;
  squad_id?: string;
  project_id?: string | null;
  creator_id: string;
  lead_agent_id: string;
  title: string;
  instructions: string;
  status: "active" | "archived" | string;
  pinned: boolean;
  next_sequence: number;
  last_read_sequence: number;
  unread_count: number;
  pending_approvals: number;
  active_tasks: number;
  /** Lightweight model-routing wait state in flight; independent from active_tasks. */
  routing?: boolean;
  members?: ChatRoomMember[];
  last_message?: ChatRoomLastMessage | null;
  summary?: ChatRoomSummary | null;
  approvals?: ChatRoomApproval[];
  tasks?: ChatRoomTask[];
  created_at: string;
  updated_at: string;
}

import type { Attachment } from "./attachment";

export interface ChatRoomMessage {
  id: string;
  room_id: string;
  sequence: number;
  sender_type: "member" | "agent" | "system" | string;
  sender_id?: string;
  content: string;
  reply_to_message_id?: string;
  task_id?: string;
  message_kind: string;
  metadata?: Record<string, unknown>;
  attachments?: Attachment[];
  created_at: string;
}

export interface ChatRoomMessageSearchResult extends ChatRoomMessage {
  snippet?: string;
  sender_name?: string;
}

export interface ChatRoomRoutine {
  id: string;
  workspace_id: string;
  room_id: string;
  name: string;
  instruction: string;
  schedule_type: "cron" | "interval" | string;
  cron_expression?: string;
  interval_seconds?: number;
  timezone: string;
  target_mode: "route" | "members" | string;
  target_agent_ids: string[];
  status: "active" | "paused" | string;
  max_runs?: number;
  max_runs_per_day?: number;
  missed_policy: "skip" | "catch_up" | string;
  next_run_at?: string;
  last_run_at?: string;
  run_count: number;
  created_by_type: string;
  created_by_id?: string;
  created_at: string;
  updated_at: string;
}

export interface ChatRoomRoutineRun {
  id: string;
  routine_id: string;
  room_id: string;
  planned_at: string;
  status: "succeeded" | "failed" | "skipped" | string;
  trigger_message_id?: string;
  task_count: number;
  attempts: number;
  error?: string;
  started_at?: string;
  finished_at?: string;
  created_at: string;
}

export interface ChatRoomMemory {
  id: string;
  room_id: string;
  text: string;
  origin: "manual" | "automatic" | string;
  protected: boolean;
  layer: "essential" | "searchable" | string;
  source_turn_id?: string;
  version: number;
  created_at: string;
  updated_at: string;
}

export interface ChatRoomMemoriesPayload {
  memories: ChatRoomMemory[];
  limit: number;
  max_chars: number;
  essential_budget_bytes: number;
  essential_used_bytes: number;
  essential_count: number;
  searchable_count: number;
  searchable_max_items: number;
  searchable_max_bytes: number;
}
