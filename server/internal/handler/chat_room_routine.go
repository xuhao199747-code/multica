package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const (
	chatRoomRoutineMinIntervalSeconds = 180
	chatRoomRoutineMaxInstructionLen  = 4000
	chatRoomRoutineMaxNameLen         = 120
	chatRoomRoutineDefaultTimezone    = "UTC"
	// Keep in sync with scheduler.ChatRoomRoutineDispatchJob MaxAttempts.
	chatRoomRoutineMaxAttempts = 3
)

var (
	chatRoomRoutineNow          = func() time.Time { return time.Now().UTC() }
	chatRoomRoutineMissedWindow = 2 * time.Minute
)

type ChatRoomRoutineResponse struct {
	ID              string   `json:"id"`
	WorkspaceID     string   `json:"workspace_id"`
	RoomID          string   `json:"room_id"`
	Name            string   `json:"name"`
	Instruction     string   `json:"instruction"`
	ScheduleType    string   `json:"schedule_type"`
	CronExpression  string   `json:"cron_expression,omitempty"`
	IntervalSeconds int      `json:"interval_seconds,omitempty"`
	Timezone        string   `json:"timezone"`
	TargetMode      string   `json:"target_mode"`
	TargetAgentIDs  []string `json:"target_agent_ids"`
	Status          string   `json:"status"`
	MaxRuns         *int     `json:"max_runs,omitempty"`
	MaxRunsPerDay   *int     `json:"max_runs_per_day,omitempty"`
	MissedPolicy    string   `json:"missed_policy"`
	NextRunAt       string   `json:"next_run_at,omitempty"`
	LastRunAt       string   `json:"last_run_at,omitempty"`
	RunCount        int64    `json:"run_count"`
	CreatedByType   string   `json:"created_by_type"`
	CreatedByID     string   `json:"created_by_id,omitempty"`
	CreatedAt       string   `json:"created_at"`
	UpdatedAt       string   `json:"updated_at"`
}

type ChatRoomRoutineRunResponse struct {
	ID               string `json:"id"`
	RoutineID        string `json:"routine_id"`
	RoomID           string `json:"room_id"`
	PlannedAt        string `json:"planned_at"`
	Status           string `json:"status"`
	TriggerMessageID string `json:"trigger_message_id,omitempty"`
	TaskCount        int    `json:"task_count"`
	Attempts         int    `json:"attempts"`
	Error            string `json:"error,omitempty"`
	StartedAt        string `json:"started_at,omitempty"`
	FinishedAt       string `json:"finished_at,omitempty"`
	CreatedAt        string `json:"created_at"`
}

func parseRoutineTargetAgentIDs(raw []byte) []string {
	out := []string{}
	if len(raw) == 0 {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

const legacyOneShotReminderRoutineError = "one-shot reminder routines (max_runs=1 with a name starting with 提醒：) are no longer supported; group reminders now use the unified chat_wakeup room reminder mechanism"

func isLegacyOneShotReminderRoutine(name string, maxRuns pgtype.Int4) bool {
	return maxRuns.Valid && maxRuns.Int32 == 1 && strings.HasPrefix(strings.TrimSpace(name), "提醒：")
}

func chatRoomRoutineToResponse(r db.ChatRoomRoutine) ChatRoomRoutineResponse {
	resp := ChatRoomRoutineResponse{
		ID:              uuidToString(r.ID),
		WorkspaceID:     uuidToString(r.WorkspaceID),
		RoomID:          uuidToString(r.RoomID),
		Name:            r.Name,
		Instruction:     r.Instruction,
		ScheduleType:    r.ScheduleType,
		CronExpression:  r.CronExpression.String,
		IntervalSeconds: int(r.IntervalSeconds.Int32),
		Timezone:        r.Timezone,
		TargetMode:      r.TargetMode,
		TargetAgentIDs:  parseRoutineTargetAgentIDs(r.TargetAgentIDs),
		Status:          r.Status,
		MissedPolicy:    r.MissedPolicy,
		NextRunAt:       timestampToString(r.NextRunAt),
		LastRunAt:       timestampToString(r.LastRunAt),
		RunCount:        r.RunCount,
		CreatedByType:   r.CreatedByType,
		CreatedByID:     uuidToString(r.CreatedByID),
		CreatedAt:       timestampToString(r.CreatedAt),
		UpdatedAt:       timestampToString(r.UpdatedAt),
	}
	if r.MaxRuns.Valid {
		v := int(r.MaxRuns.Int32)
		resp.MaxRuns = &v
	}
	if r.MaxRunsPerDay.Valid {
		v := int(r.MaxRunsPerDay.Int32)
		resp.MaxRunsPerDay = &v
	}
	return resp
}

func chatRoomRoutineRunToResponse(r db.ChatRoomRoutineRun) ChatRoomRoutineRunResponse {
	return ChatRoomRoutineRunResponse{
		ID:               uuidToString(r.ID),
		RoutineID:        uuidToString(r.RoutineID),
		RoomID:           uuidToString(r.RoomID),
		PlannedAt:        timestampToString(r.PlannedAt),
		Status:           r.Status,
		TriggerMessageID: uuidToString(r.TriggerMessageID),
		TaskCount:        int(r.TaskCount),
		Attempts:         int(r.Attempts),
		Error:            r.Error,
		StartedAt:        timestampToString(r.StartedAt),
		FinishedAt:       timestampToString(r.FinishedAt),
		CreatedAt:        timestampToString(r.CreatedAt),
	}
}

// routineNullableInt distinguishes "omitted" from an explicit JSON null so
// update can clear max_runs / max_runs_per_day after they were set.
type routineNullableInt struct {
	Set   bool
	Value *int
}

func (n *routineNullableInt) UnmarshalJSON(data []byte) error {
	n.Set = true
	if strings.TrimSpace(string(data)) == "null" {
		n.Value = nil
		return nil
	}
	var v int
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	n.Value = &v
	return nil
}

type chatRoomRoutineRequest struct {
	Name            *string            `json:"name"`
	Instruction     *string            `json:"instruction"`
	ScheduleType    *string            `json:"schedule_type"`
	CronExpression  *string            `json:"cron_expression"`
	IntervalSeconds *int               `json:"interval_seconds"`
	Timezone        *string            `json:"timezone"`
	TargetMode      *string            `json:"target_mode"`
	TargetAgentIDs  *[]string          `json:"target_agent_ids"`
	MaxRuns         routineNullableInt `json:"max_runs"`
	MaxRunsPerDay   routineNullableInt `json:"max_runs_per_day"`
	MissedPolicy    *string            `json:"missed_policy"`
}

type validatedChatRoomRoutine struct {
	Name            string
	Instruction     string
	ScheduleType    string
	CronExpression  pgtype.Text
	IntervalSeconds pgtype.Int4
	Timezone        string
	TargetMode      string
	TargetAgentIDs  []byte
	MaxRuns         pgtype.Int4
	MaxRunsPerDay   pgtype.Int4
	MissedPolicy    string
	NextRunAt       pgtype.Timestamptz
}

func (h *Handler) nextChatRoomRoutineOccurrence(ctx context.Context, room db.ChatRoom, scheduleType, cronExpr string, intervalSeconds int, timezone string, after time.Time) (time.Time, error) {
	_ = ctx
	_ = room
	switch scheduleType {
	case "interval":
		if intervalSeconds < chatRoomRoutineMinIntervalSeconds {
			return time.Time{}, fmt.Errorf("minimum interval is %d seconds", chatRoomRoutineMinIntervalSeconds)
		}
		return after.UTC().Add(time.Duration(intervalSeconds) * time.Second), nil
	case "cron":
		next, err := service.NextOccurrenceAfterUTC(cronExpr, timezone, after.UTC())
		if err != nil {
			return time.Time{}, err
		}
		if next.IsZero() {
			return time.Time{}, errors.New("cron expression has no upcoming occurrence")
		}
		second, err := service.NextOccurrenceAfterUTC(cronExpr, timezone, next)
		if err != nil || second.IsZero() {
			return time.Time{}, errors.New("cron expression must occur at least once")
		}
		if second.Sub(next) < time.Duration(chatRoomRoutineMinIntervalSeconds)*time.Second {
			return time.Time{}, fmt.Errorf("cron frequency is too high: minimum interval is %d seconds", chatRoomRoutineMinIntervalSeconds)
		}
		return next, nil
	default:
		return time.Time{}, errors.New("invalid schedule_type")
	}
}

// validateChatRoomRoutine merges a request over the existing routine (when
// editing) and validates every invariant server-side. NextRunAt is anchored at
// baseTime (now on create/update/resume).
func (h *Handler) validateChatRoomRoutine(ctx context.Context, room db.ChatRoom, existing *db.ChatRoomRoutine, req chatRoomRoutineRequest, baseTime time.Time) (validatedChatRoomRoutine, error) {
	var out validatedChatRoomRoutine
	str := func(p *string, fallback string) string {
		if p == nil {
			return fallback
		}
		return strings.TrimSpace(*p)
	}
	oldName, oldInstruction, oldScheduleType, oldCron, oldInterval, oldTZ := "", "", "", "", 0, chatRoomRoutineDefaultTimezone
	oldTargetMode, oldMissed := "route", "skip"
	oldAgents := []string{}
	var oldMaxRuns, oldMaxRunsPerDay *int
	if existing != nil {
		oldName = existing.Name
		oldInstruction = existing.Instruction
		oldScheduleType = existing.ScheduleType
		oldCron = existing.CronExpression.String
		oldInterval = int(existing.IntervalSeconds.Int32)
		oldTZ = existing.Timezone
		oldTargetMode = existing.TargetMode
		oldMissed = existing.MissedPolicy
		oldAgents = parseRoutineTargetAgentIDs(existing.TargetAgentIDs)
		if existing.MaxRuns.Valid {
			v := int(existing.MaxRuns.Int32)
			oldMaxRuns = &v
		}
		if existing.MaxRunsPerDay.Valid {
			v := int(existing.MaxRunsPerDay.Int32)
			oldMaxRunsPerDay = &v
		}
	}
	out.Instruction = str(req.Instruction, oldInstruction)
	if out.Instruction == "" {
		return out, errors.New("instruction is required")
	}
	if utf8.RuneCountInString(out.Instruction) > chatRoomRoutineMaxInstructionLen {
		return out, fmt.Errorf("instruction exceeds %d characters", chatRoomRoutineMaxInstructionLen)
	}
	out.Name = str(req.Name, oldName)
	if out.Name == "" {
		short := []rune(out.Instruction)
		if len(short) > 24 {
			short = short[:24]
		}
		out.Name = string(short)
	}
	if utf8.RuneCountInString(out.Name) > chatRoomRoutineMaxNameLen {
		return out, fmt.Errorf("name exceeds %d characters", chatRoomRoutineMaxNameLen)
	}
	out.ScheduleType = strings.ToLower(str(req.ScheduleType, oldScheduleType))
	cronRaw := str(req.CronExpression, oldCron)
	if out.ScheduleType == "" {
		if cronRaw != "" {
			out.ScheduleType = "cron"
		} else {
			out.ScheduleType = "interval"
		}
	}
	interval := oldInterval
	if req.IntervalSeconds != nil {
		interval = *req.IntervalSeconds
	}
	if out.ScheduleType != "cron" && out.ScheduleType != "interval" {
		return out, errors.New("invalid schedule_type")
	}
	if out.ScheduleType == "interval" && interval < chatRoomRoutineMinIntervalSeconds {
		return out, fmt.Errorf("minimum interval is %d seconds", chatRoomRoutineMinIntervalSeconds)
	}
	if out.ScheduleType == "cron" && cronRaw == "" {
		return out, errors.New("cron_expression is required for cron schedules")
	}
	out.Timezone = str(req.Timezone, oldTZ)
	if out.Timezone == "" {
		out.Timezone = chatRoomRoutineDefaultTimezone
	}
	if err := service.ValidateTimezone(out.Timezone); err != nil {
		return out, errors.New("invalid timezone")
	}
	out.TargetMode = strings.ToLower(str(req.TargetMode, oldTargetMode))
	if out.TargetMode == "" {
		out.TargetMode = "route"
	}
	if out.TargetMode != "route" && out.TargetMode != "members" {
		return out, errors.New("invalid target_mode")
	}
	agentIDs := oldAgents
	if req.TargetAgentIDs != nil {
		agentIDs = *req.TargetAgentIDs
	}
	members, merr := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if merr != nil {
		return out, merr
	}
	type memberChoice struct {
		id   string
		name string
	}
	choices := make([]memberChoice, 0, len(members))
	memberSet := map[string]bool{}
	for _, m := range members {
		id := uuidToString(m.AgentID)
		memberSet[id] = true
		name := ""
		if agent, aerr := h.Queries.GetAgent(ctx, m.AgentID); aerr == nil {
			name = strings.ToLower(strings.TrimSpace(agent.Name))
		}
		choices = append(choices, memberChoice{id: id, name: name})
	}
	cleanIDs := make([]string, 0, len(agentIDs))
	seen := map[string]bool{}
	for _, raw := range agentIDs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		idStr := ""
		if id, err := util.ParseUUID(raw); err == nil {
			s := uuidToString(id)
			if !memberSet[s] {
				return out, errors.New("target_agent_ids must be room members")
			}
			idStr = s
		} else {
			lower := strings.ToLower(raw)
			for _, c := range choices {
				if c.name == lower || (c.name != "" && strings.Contains(c.name, lower)) {
					idStr = c.id
					break
				}
			}
			if idStr == "" {
				return out, errors.New("invalid target_agent_ids")
			}
		}
		if !seen[idStr] {
			seen[idStr] = true
			cleanIDs = append(cleanIDs, idStr)
		}
	}
	if out.TargetMode == "members" {
		if len(cleanIDs) == 0 {
			return out, errors.New("target_agent_ids is required when target_mode is members")
		}
	} else {
		cleanIDs = []string{}
	}
	rawIDs, _ := json.Marshal(cleanIDs)
	out.TargetAgentIDs = rawIDs
	out.MissedPolicy = strings.ToLower(str(req.MissedPolicy, oldMissed))
	if out.MissedPolicy == "" {
		out.MissedPolicy = "skip"
	}
	if out.MissedPolicy != "skip" && out.MissedPolicy != "catch_up" {
		return out, errors.New("invalid missed_policy")
	}
	maxRuns := oldMaxRuns
	if req.MaxRuns.Set {
		maxRuns = req.MaxRuns.Value
	}
	if maxRuns != nil {
		if *maxRuns <= 0 {
			return out, errors.New("max_runs must be positive")
		}
		out.MaxRuns = pgtype.Int4{Int32: int32(*maxRuns), Valid: true}
	}
	if isLegacyOneShotReminderRoutine(out.Name, out.MaxRuns) {
		return out, errors.New(legacyOneShotReminderRoutineError)
	}
	maxPerDay := oldMaxRunsPerDay
	if req.MaxRunsPerDay.Set {
		maxPerDay = req.MaxRunsPerDay.Value
	}
	if maxPerDay != nil {
		if *maxPerDay <= 0 {
			return out, errors.New("max_runs_per_day must be positive")
		}
		out.MaxRunsPerDay = pgtype.Int4{Int32: int32(*maxPerDay), Valid: true}
	}
	if out.ScheduleType == "cron" {
		out.CronExpression = pgtype.Text{String: cronRaw, Valid: true}
	}
	if out.ScheduleType == "interval" {
		out.IntervalSeconds = pgtype.Int4{Int32: int32(interval), Valid: true}
	}
	next, err := h.nextChatRoomRoutineOccurrence(ctx, room, out.ScheduleType, cronRaw, interval, out.Timezone, baseTime)
	if err != nil {
		return out, err
	}
	out.NextRunAt = pgtype.Timestamptz{Time: next, Valid: true}
	return out, nil
}

// ---- Human API ----

func (h *Handler) ListChatRoomRoutines(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), false)
	if !ok {
		return
	}
	h.writeRoomRoutinesList(w, r, room)
}

func (h *Handler) writeRoomRoutinesList(w http.ResponseWriter, r *http.Request, room db.ChatRoom) {
	routines, err := h.Queries.ListChatRoomRoutines(r.Context(), room.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list room routines")
		return
	}
	out := make([]ChatRoomRoutineResponse, 0, len(routines))
	for _, rt := range routines {
		out = append(out, chatRoomRoutineToResponse(rt))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"routines":              out,
		"min_interval_seconds":  chatRoomRoutineMinIntervalSeconds,
		"missed_window_seconds": int(chatRoomRoutineMissedWindow.Seconds()),
		"default_timezone":      chatRoomRoutineDefaultTimezone,
	})
}

func (h *Handler) CreateChatRoomRoutine(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), true)
	if !ok {
		return
	}
	var req chatRoomRoutineRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	validated, err := h.validateChatRoomRoutine(r.Context(), room, nil, req, chatRoomRoutineNow())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := h.Queries.CreateChatRoomRoutine(r.Context(), db.CreateChatRoomRoutineParams{
		ID:              dbid.NewV7(),
		WorkspaceID:     room.WorkspaceID,
		RoomID:          room.ID,
		Name:            validated.Name,
		Instruction:     validated.Instruction,
		ScheduleType:    validated.ScheduleType,
		CronExpression:  validated.CronExpression,
		IntervalSeconds: validated.IntervalSeconds,
		Timezone:        validated.Timezone,
		TargetMode:      validated.TargetMode,
		TargetAgentIDs:  validated.TargetAgentIDs,
		Status:          "active",
		MaxRuns:         validated.MaxRuns,
		MaxRunsPerDay:   validated.MaxRunsPerDay,
		MissedPolicy:    validated.MissedPolicy,
		NextRunAt:       validated.NextRunAt,
		CreatedByType:   "member",
		CreatedByID:     parseUUID(userID),
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create room routine")
		return
	}
	h.publishRoutineUpdate(r.Context(), room)
	writeJSON(w, http.StatusCreated, chatRoomRoutineToResponse(created))
}

func (h *Handler) UpdateChatRoomRoutine(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), true)
	if !ok {
		return
	}
	h.updateRoutineForRoom(w, r, room)
}

func (h *Handler) updateRoutineForRoom(w http.ResponseWriter, r *http.Request, room db.ChatRoom) {
	routineID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "routineId"), "routine id")
	if !ok {
		return
	}
	existing, err := h.Queries.GetChatRoomRoutineInRoom(r.Context(), routineID, room.ID)
	if err != nil {
		writeError(w, http.StatusNotFound, "routine not found")
		return
	}
	var req chatRoomRoutineRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	validated, err := h.validateChatRoomRoutine(r.Context(), room, &existing, req, chatRoomRoutineNow())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated, err := h.Queries.UpdateChatRoomRoutine(r.Context(), db.UpdateChatRoomRoutineParams{
		ID:              existing.ID,
		RoomID:          room.ID,
		Name:            validated.Name,
		Instruction:     validated.Instruction,
		ScheduleType:    validated.ScheduleType,
		CronExpression:  validated.CronExpression,
		IntervalSeconds: validated.IntervalSeconds,
		Timezone:        validated.Timezone,
		TargetMode:      validated.TargetMode,
		TargetAgentIDs:  validated.TargetAgentIDs,
		MaxRuns:         validated.MaxRuns,
		MaxRunsPerDay:   validated.MaxRunsPerDay,
		MissedPolicy:    validated.MissedPolicy,
		NextRunAt:       validated.NextRunAt,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to update room routine")
		return
	}
	h.publishRoutineUpdate(r.Context(), room)
	writeJSON(w, http.StatusOK, chatRoomRoutineToResponse(updated))
}

func (h *Handler) PauseChatRoomRoutine(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), true)
	if !ok {
		return
	}
	h.pauseRoutineForRoom(w, r, room)
}

func (h *Handler) pauseRoutineForRoom(w http.ResponseWriter, r *http.Request, room db.ChatRoom) {
	routineID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "routineId"), "routine id")
	if !ok {
		return
	}
	updated, err := h.Queries.SetChatRoomRoutineStatus(r.Context(), routineID, room.ID, "paused", pgtype.Timestamptz{})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "routine not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to pause room routine")
		return
	}
	h.publishRoutineUpdate(r.Context(), room)
	writeJSON(w, http.StatusOK, chatRoomRoutineToResponse(updated))
}

func (h *Handler) ResumeChatRoomRoutine(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), true)
	if !ok {
		return
	}
	h.resumeRoutineForRoom(w, r, room)
}

func (h *Handler) resumeRoutineForRoom(w http.ResponseWriter, r *http.Request, room db.ChatRoom) {
	routineID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "routineId"), "routine id")
	if !ok {
		return
	}
	existing, err := h.Queries.GetChatRoomRoutineInRoom(r.Context(), routineID, room.ID)
	if err != nil {
		writeError(w, http.StatusNotFound, "routine not found")
		return
	}
	if _, legacyErr := h.Queries.GetChatWakeupByLegacyRoutineID(r.Context(), existing.ID); legacyErr == nil {
		writeError(w, http.StatusConflict, "this one-shot reminder routine was migrated to chat wakeups")
		return
	}
	if isLegacyOneShotReminderRoutine(existing.Name, existing.MaxRuns) {
		writeError(w, http.StatusConflict, legacyOneShotReminderRoutineError)
		return
	}
	now := chatRoomRoutineNow()
	if existing.MaxRuns.Valid && existing.RunCount >= int64(existing.MaxRuns.Int32) {
		writeError(w, http.StatusConflict, "routine has reached its max_runs limit")
		return
	}
	next, err := h.nextChatRoomRoutineOccurrence(r.Context(), room, existing.ScheduleType, existing.CronExpression.String, int(existing.IntervalSeconds.Int32), existing.Timezone, now)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated, err := h.Queries.SetChatRoomRoutineStatus(r.Context(), routineID, room.ID, "active", pgtype.Timestamptz{Time: next, Valid: true})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to resume room routine")
		return
	}
	h.publishRoutineUpdate(r.Context(), room)
	writeJSON(w, http.StatusOK, chatRoomRoutineToResponse(updated))
}

func (h *Handler) DeleteChatRoomRoutine(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), false)
	if !ok {
		return
	}
	h.deleteRoutineForRoom(w, r, room)
}

func (h *Handler) deleteRoutineForRoom(w http.ResponseWriter, r *http.Request, room db.ChatRoom) {
	routineID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "routineId"), "routine id")
	if !ok {
		return
	}
	deleted, err := h.Queries.DeleteChatRoomRoutine(r.Context(), routineID, room.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to delete room routine")
		return
	}
	if deleted == 0 {
		writeError(w, http.StatusNotFound, "routine not found")
		return
	}
	_, _ = h.DB.Exec(r.Context(), `DELETE FROM chat_room_routine_run WHERE routine_id = $1 AND room_id = $2`, routineID, room.ID)
	h.publishRoutineUpdate(r.Context(), room)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": uuidToString(routineID)})
}

func (h *Handler) ListChatRoomRoutineRuns(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	room, ok := h.humanRoomAccess(w, r, userID, workspaceID, chi.URLParam(r, "roomId"), false)
	if !ok {
		return
	}
	h.writeRoutineRuns(w, r, room)
}

func (h *Handler) writeRoutineRuns(w http.ResponseWriter, r *http.Request, room db.ChatRoom) {
	routineID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "routineId"), "routine id")
	if !ok {
		return
	}
	if _, err := h.Queries.GetChatRoomRoutineInRoom(r.Context(), routineID, room.ID); err != nil {
		writeError(w, http.StatusNotFound, "routine not found")
		return
	}
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 && v <= 200 {
			limit = v
		}
	}
	runs, err := h.Queries.ListChatRoomRoutineRuns(r.Context(), routineID, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list routine runs")
		return
	}
	out := make([]ChatRoomRoutineRunResponse, 0, len(runs))
	for _, run := range runs {
		out = append(out, chatRoomRoutineRunToResponse(run))
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": out})
}

func (h *Handler) publishRoutineUpdate(ctx context.Context, room db.ChatRoom) {
	h.publishChatRoom(protocol.EventChatRoomUpdated, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
		"room_id": uuidToString(room.ID),
	})
}

// ---- Agent-facing (task-token scoped) routine API ----

// roomTaskAllowsRoutineManagement enforces "only a human request can manage
// routines": the task's root trigger must be a real member message, never a
// routine/system message or a routine-originated task. This also stops a
// routine-triggered agent run from creating or modifying more routines.
func roomTaskAllowsRoutineManagement(ctx context.Context, h *Handler, scope roomAgentScope) (bool, string) {
	root := scope.RoomTask
	if scope.RoomTask.RootTaskID.Valid {
		if loaded, err := h.Queries.GetChatRoomTask(ctx, scope.RoomTask.RootTaskID); err == nil {
			root = loaded
		}
	}
	if len(root.Metadata) > 0 {
		var meta struct {
			Source string `json:"source"`
		}
		if err := json.Unmarshal(root.Metadata, &meta); err == nil && meta.Source == "routine" {
			return false, "routine-triggered runs cannot manage routines"
		}
	}
	if !root.TriggerMessageID.Valid {
		return false, "room routines can only be managed when explicitly requested by a member"
	}
	msg, err := h.Queries.GetChatRoomMessage(ctx, root.TriggerMessageID)
	if err != nil || msg.RoomID != scope.Room.ID {
		return false, "room routines can only be managed when explicitly requested by a member"
	}
	if msg.SenderType != "member" {
		return false, "room routines can only be managed when explicitly requested by a member"
	}
	if len(msg.Metadata) > 0 {
		var meta struct {
			Source string `json:"source"`
		}
		if err := json.Unmarshal(msg.Metadata, &meta); err == nil && meta.Source == "routine" {
			return false, "routine-triggered runs cannot manage routines"
		}
	}
	return true, ""
}

func (h *Handler) requireRoutineManage(w http.ResponseWriter, r *http.Request, scope roomAgentScope) bool {
	if ok, reason := roomTaskAllowsRoutineManagement(r.Context(), h, scope); !ok {
		writeError(w, http.StatusForbidden, reason)
		return false
	}
	return true
}

func (h *Handler) AgentRoomRoutineList(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.agentRoomScope(w, r)
	if !ok {
		return
	}
	h.writeRoomRoutinesList(w, r, scope.Room)
}

func (h *Handler) AgentRoomRoutineCreate(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.agentRoomScope(w, r)
	if !ok || !h.requireRoutineManage(w, r, scope) {
		return
	}
	if scope.Room.Status != "active" {
		writeError(w, http.StatusBadRequest, "chat room is archived")
		return
	}
	var req chatRoomRoutineRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	validated, err := h.validateChatRoomRoutine(r.Context(), scope.Room, nil, req, chatRoomRoutineNow())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := h.Queries.CreateChatRoomRoutine(r.Context(), db.CreateChatRoomRoutineParams{
		ID:              dbid.NewV7(),
		WorkspaceID:     scope.Room.WorkspaceID,
		RoomID:          scope.Room.ID,
		Name:            validated.Name,
		Instruction:     validated.Instruction,
		ScheduleType:    validated.ScheduleType,
		CronExpression:  validated.CronExpression,
		IntervalSeconds: validated.IntervalSeconds,
		Timezone:        validated.Timezone,
		TargetMode:      validated.TargetMode,
		TargetAgentIDs:  validated.TargetAgentIDs,
		Status:          "active",
		MaxRuns:         validated.MaxRuns,
		MaxRunsPerDay:   validated.MaxRunsPerDay,
		MissedPolicy:    validated.MissedPolicy,
		NextRunAt:       validated.NextRunAt,
		CreatedByType:   "agent",
		CreatedByID:     scope.Task.AgentID,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create room routine")
		return
	}
	h.publishRoutineUpdate(r.Context(), scope.Room)
	writeJSON(w, http.StatusCreated, chatRoomRoutineToResponse(created))
}

func (h *Handler) AgentRoomRoutineUpdate(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.agentRoomScope(w, r)
	if !ok || !h.requireRoutineManage(w, r, scope) {
		return
	}
	if scope.Room.Status != "active" {
		writeError(w, http.StatusBadRequest, "chat room is archived")
		return
	}
	h.updateRoutineForRoom(w, r, scope.Room)
}

func (h *Handler) AgentRoomRoutinePause(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.agentRoomScope(w, r)
	if !ok || !h.requireRoutineManage(w, r, scope) {
		return
	}
	h.pauseRoutineForRoom(w, r, scope.Room)
}

func (h *Handler) AgentRoomRoutineResume(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.agentRoomScope(w, r)
	if !ok || !h.requireRoutineManage(w, r, scope) {
		return
	}
	if scope.Room.Status != "active" {
		writeError(w, http.StatusBadRequest, "chat room is archived")
		return
	}
	h.resumeRoutineForRoom(w, r, scope.Room)
}

func (h *Handler) AgentRoomRoutineDelete(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.agentRoomScope(w, r)
	if !ok || !h.requireRoutineManage(w, r, scope) {
		return
	}
	h.deleteRoutineForRoom(w, r, scope.Room)
}

func (h *Handler) AgentRoomRoutineRuns(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.agentRoomScope(w, r)
	if !ok {
		return
	}
	h.writeRoutineRuns(w, r, scope.Room)
}

// ---- Scheduler delivery ----

func routineOriginTaskMetadata(routine db.ChatRoomRoutine, runID pgtype.UUID, routeMode string) []byte {
	raw, _ := json.Marshal(map[string]any{
		"auto_routed": true,
		"route_mode":  routeMode,
		"source":      "routine",
		"routine_id":  uuidToString(routine.ID),
		"run_id":      uuidToString(runID),
	})
	return raw
}

func (h *Handler) advanceRoutineAfterRun(ctx context.Context, room db.ChatRoom, routine db.ChatRoomRoutine, anchor, now time.Time, increment bool) (db.ChatRoomRoutine, error) {
	next, err := h.nextChatRoomRoutineOccurrence(ctx, room, routine.ScheduleType, routine.CronExpression.String, int(routine.IntervalSeconds.Int32), routine.Timezone, anchor)
	if err != nil {
		return db.ChatRoomRoutine{}, err
	}
	for !next.After(now) {
		next, err = h.nextChatRoomRoutineOccurrence(ctx, room, routine.ScheduleType, routine.CronExpression.String, int(routine.IntervalSeconds.Int32), routine.Timezone, now)
		if err != nil {
			return db.ChatRoomRoutine{}, err
		}
		break
	}
	return h.Queries.AdvanceChatRoomRoutine(ctx, routine.ID, pgtype.Timestamptz{Time: next, Valid: true}, pgtype.Timestamptz{Time: now, Valid: true}, increment)
}

func (h *Handler) pauseRoutineIfMaxRunsReached(ctx context.Context, room db.ChatRoom, routine db.ChatRoomRoutine) {
	if routine.MaxRuns.Valid && routine.RunCount >= int64(routine.MaxRuns.Int32) {
		if _, err := h.Queries.SetChatRoomRoutineStatus(ctx, routine.ID, room.ID, "paused", pgtype.Timestamptz{}); err != nil {
			slog.Warn("chat room routine: pause after max_runs failed", "routine_id", uuidToString(routine.ID), "error", err)
		}
	}
}

// DispatchChatRoomRoutineForPlan is called by the DB-backed scheduler for one
// (routine, planned_at) occurrence. It is idempotent per plan via the run row
// and the routine's next_run_at; delivery is backend-only so 0.13.0 daemons
// need no upgrade.
func (h *Handler) DispatchChatRoomRoutineForPlan(ctx context.Context, routineArg db.ChatRoomRoutine, plannedAt time.Time, attempt int) (db.ChatRoomRoutineRun, error) {
	routine, err := h.Queries.GetChatRoomRoutine(ctx, routineArg.ID)
	if err != nil {
		return db.ChatRoomRoutineRun{}, err
	}
	if _, legacyErr := h.Queries.GetChatWakeupByLegacyRoutineID(ctx, routine.ID); legacyErr == nil {
		_, _ = h.Queries.SetChatRoomRoutineStatus(ctx, routine.ID, routine.RoomID, "paused", pgtype.Timestamptz{})
		return db.ChatRoomRoutineRun{}, errors.New("legacy reminder routine was migrated to unified chat wakeups")
	}
	room, err := h.Queries.GetChatRoom(ctx, routine.RoomID)
	if err != nil {
		return db.ChatRoomRoutineRun{}, err
	}
	if attempt < 1 {
		attempt = 1
	}
	now := chatRoomRoutineNow()
	planTS := pgtype.Timestamptz{Time: plannedAt.UTC(), Valid: true}
	run, err := h.Queries.StartChatRoomRoutineRun(ctx, dbid.NewV7(), routine.ID, room.ID, room.WorkspaceID, planTS)
	if err != nil {
		return db.ChatRoomRoutineRun{}, err
	}
	fail := func(err error) (db.ChatRoomRoutineRun, error) {
		finished, _ := h.Queries.FinishChatRoomRoutineRun(ctx, run.ID, "failed", pgtype.UUID{}, 0, err.Error())
		if finished.ID.Valid {
			run = finished
		}
		if attempt >= chatRoomRoutineMaxAttempts {
			// Final attempt: advance past this plan so the scheduler can move
			// on to the next occurrence instead of wedging on a FAILED row
			// that can no longer be claimed. The failure stays visible in
			// chat_room_routine_run.
			if _, aerr := h.advanceRoutineAfterRun(ctx, room, routine, now, now, false); aerr != nil {
				slog.Warn("chat room routine: advance after final failure failed",
					"routine_id", uuidToString(routine.ID), "planned_at", plannedAt.UTC(), "error", aerr)
			}
			return run, nil
		}
		return run, err
	}
	if room.Status != "active" || routine.Status != "active" {
		reason := "routine_inactive"
		if room.Status != "active" {
			reason = "room_inactive"
			// Advance past the missed slot so an unarchived room resumes on
			// its next occurrence instead of sticking on a consumed plan time.
			if routine.Status == "active" {
				if _, aerr := h.advanceRoutineAfterRun(ctx, room, routine, now, now, false); aerr != nil {
					slog.Warn("chat room routine: advance after inactive room failed",
						"routine_id", uuidToString(routine.ID), "error", aerr)
				}
			}
		}
		return h.Queries.FinishChatRoomRoutineRun(ctx, run.ID, "skipped", pgtype.UUID{}, 0, reason)
	}
	if routine.MaxRuns.Valid && routine.RunCount >= int64(routine.MaxRuns.Int32) {
		_, _ = h.Queries.SetChatRoomRoutineStatus(ctx, routine.ID, room.ID, "paused", pgtype.Timestamptz{})
		return h.Queries.FinishChatRoomRoutineRun(ctx, run.ID, "skipped", pgtype.UUID{}, 0, "max_runs_reached")
	}
	if routine.MaxRunsPerDay.Valid {
		since := pgtype.Timestamptz{Time: now.Add(-24 * time.Hour), Valid: true}
		count, cerr := h.Queries.CountChatRoomRoutineRunsSince(ctx, routine.ID, since)
		if cerr != nil {
			return fail(cerr)
		}
		if count >= int(routine.MaxRunsPerDay.Int32) {
			if _, aerr := h.advanceRoutineAfterRun(ctx, room, routine, now, now, false); aerr != nil {
				return fail(aerr)
			}
			return h.Queries.FinishChatRoomRoutineRun(ctx, run.ID, "skipped", pgtype.UUID{}, 0, "max_runs_per_day_reached")
		}
	}
	if late := now.Sub(plannedAt.UTC()); late > chatRoomRoutineMissedWindow && routine.MissedPolicy == "skip" {
		if _, aerr := h.advanceRoutineAfterRun(ctx, room, routine, now, now, false); aerr != nil {
			return fail(aerr)
		}
		return h.Queries.FinishChatRoomRoutineRun(ctx, run.ID, "skipped", pgtype.UUID{}, 0, "missed_window_skipped")
	}

	members, err := h.Queries.ListChatRoomMembers(ctx, room.ID)
	if err != nil {
		return fail(err)
	}

	// Reuse the trigger message on retry instead of duplicating it in the room.
	var msg db.ChatRoomMessage
	if run.TriggerMessageID.Valid {
		if existing, gerr := h.Queries.GetChatRoomMessage(ctx, run.TriggerMessageID); gerr == nil && existing.RoomID == room.ID {
			msg = existing
		}
	}
	if !msg.ID.Valid {
		seq, serr := h.Queries.NextChatRoomSequence(ctx, room.ID)
		if serr != nil {
			return fail(serr)
		}
		meta, _ := json.Marshal(map[string]any{
			"source":       "routine",
			"routine_id":   uuidToString(routine.ID),
			"routine_name": routine.Name,
			"run_id":       uuidToString(run.ID),
			"planned_at":   plannedAt.UTC().Format(time.RFC3339),
		})
		msg, serr = h.Queries.CreateChatRoomMessage(ctx, db.CreateChatRoomMessageParams{
			ID:          dbid.NewV7(),
			RoomID:      room.ID,
			Sequence:    seq,
			SenderType:  "system",
			Content:     routine.Instruction,
			MessageKind: "routine",
			Metadata:    meta,
		})
		if serr != nil {
			return fail(serr)
		}
		// Persist immediately so a retry of this same plan loads the existing
		// message rather than posting a duplicate routine message.
		if perr := h.Queries.SetChatRoomRoutineRunTriggerMessage(ctx, run.ID, msg.ID); perr != nil {
			return fail(perr)
		}
		run.TriggerMessageID = msg.ID
		h.publishChatRoom(protocol.EventChatRoomMessage, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
			"room_id": uuidToString(room.ID), "message": chatRoomMessageToResponse(msg),
		})
	}

	// If a prior attempt already created tasks for this trigger, don't duplicate.
	if tasks, terr := h.Queries.ListChatRoomTasks(ctx, room.ID, 100); terr == nil {
		existingCount := 0
		for _, t := range tasks {
			if t.TriggerMessageID.Valid && uuidToString(t.TriggerMessageID) == uuidToString(msg.ID) {
				existingCount++
			}
		}
		if existingCount > 0 {
			updated, aerr := h.advanceRoutineAfterRun(ctx, room, routine, plannedAt.UTC(), now, true)
			if aerr != nil {
				return fail(aerr)
			}
			h.pauseRoutineIfMaxRunsReached(ctx, room, updated)
			return h.Queries.FinishChatRoomRoutineRun(ctx, run.ID, "succeeded", msg.ID, existingCount, "")
		}
	}

	var targets []roomMemberInfo
	if routine.TargetMode == "members" {
		infos := h.availableRoomMemberInfos(ctx, members)
		for _, idStr := range parseRoutineTargetAgentIDs(routine.TargetAgentIDs) {
			id, perr := util.ParseUUID(idStr)
			if perr != nil {
				continue
			}
			if info, ok := roomMemberInfoByID(infos, id); ok {
				targets = append(targets, info)
			}
		}
		if len(targets) == 0 {
			// Members mode must stay targeted: never fall back to route/leader
			// or broadcast to other members when the selected ones are gone.
			return fail(errors.New("no selected routine member available"))
		}
	}
	if len(targets) == 0 {
		route, rerr := h.resolveRoomMessageRoute(ctx, room, members, routine.Instruction, nil)
		if rerr != nil {
			return fail(rerr)
		}
		if route.Mode == "duty_route" {
			// DAWE-99: the lightweight model route is a live-send path with a
			// short wait budget. A scheduled routine must deliver reliably, so
			// it falls back to the leader when no explicit rule matched.
			route = h.roomLeaderFallbackRoute(ctx, room, members)
		}
		targets = route.Targets
		if len(targets) == 0 {
			if info, ok := roomLeaderInfo(h.availableRoomMemberInfos(ctx, members), room); ok {
				targets = []roomMemberInfo{info}
			}
		}
	}
	if len(targets) == 0 {
		return fail(errors.New("no room member available for routine delivery"))
	}
	created := make([]db.ChatRoomTask, 0, len(targets))
	for _, target := range targets {
		instruction := routine.Instruction
		expected := roomExpectedReply(target.Member.Role, false, "route_auto")
		rt, terr := h.createAndEnqueueRoomRootTask(ctx, room, target.Member.AgentID, target.Member.Role,
			instruction, expected, msg.ID, room.CreatorID, false, routineOriginTaskMetadata(routine, run.ID, "routine"))
		if terr != nil {
			slog.Warn("chat room routine: enqueue target failed",
				"room_id", uuidToString(room.ID), "routine_id", uuidToString(routine.ID),
				"agent_id", uuidToString(target.Member.AgentID), "error", terr)
			continue
		}
		created = append(created, rt)
	}
	if len(created) == 0 {
		return fail(errors.New("failed to enqueue routine targets"))
	}
	updated, aerr := h.advanceRoutineAfterRun(ctx, room, routine, plannedAt.UTC(), now, true)
	if aerr != nil {
		return fail(aerr)
	}
	h.pauseRoutineIfMaxRunsReached(ctx, room, updated)
	h.publishChatRoom(protocol.EventChatRoomListChanged, uuidToString(room.WorkspaceID), uuidToString(room.CreatorID), uuidToString(room.ID), map[string]any{
		"room_id": uuidToString(room.ID),
	})
	finished, err := h.Queries.FinishChatRoomRoutineRun(ctx, run.ID, "succeeded", msg.ID, len(created), "")
	if err != nil {
		return run, err
	}
	return finished, nil
}
