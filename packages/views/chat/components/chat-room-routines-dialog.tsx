"use client";

import { useCallback, useEffect, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import {
  ChevronDown,
  Clock,
  Pause,
  Pencil,
  Play,
  Plus,
  RefreshCw,
  Settings2,
  Trash2,
} from "@multica/ui/icons";
import { api } from "@multica/core/api";
import type { ChatRoom, ChatRoomRoutine, ChatRoomRoutineRun } from "@multica/core/types";
import {
  chatRoomRoutinesOptions,
  useChatRoomRoutineMutations,
} from "@multica/core/chat/rooms";
import { Button } from "@multica/ui/components/ui/button";
import { Checkbox } from "@multica/ui/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@multica/ui/components/ui/dialog";
import { Input } from "@multica/ui/components/ui/input";
import { Label } from "@multica/ui/components/ui/label";
import { Spinner } from "@multica/ui/components/ui/spinner";
import { Textarea } from "@multica/ui/components/ui/textarea";
import { cn } from "@multica/ui/lib/utils";
import { useLocale, useT } from "../../i18n";
import { roomSelectClassName } from "./chat-room-create-dialog";
import {
  DEFAULT_ROUTINE_MIN_INTERVAL_SECONDS,
  ROUTINE_TIMEZONES,
  buildRoutineSchedulePayload,
  defaultScheduleDraft,
  intervalDraftFromSeconds,
  parseCronDraft,
  parseTimeValue,
  resolveDefaultRoutineTimezone,
  scheduleDraftFromRoutine,
  timezoneDisplayLabel,
  timezoneShortLabel,
  type RoutineIntervalUnit,
  type RoutineScheduleDraft,
} from "./chat-room-routine-schedule";

function toastError(err: unknown, fallback: string) {
  if (err instanceof Error && err.message.trim()) {
    console.debug("[chat-room-routines]", fallback, err.message);
  }
  toast.error(fallback);
}

function formatUnitValue(
  amount: string | number,
  unit: RoutineIntervalUnit,
  locale: string,
): string {
  const value = Number(amount);
  const safe = Number.isFinite(value) && value > 0 ? value : 0;
  const intlUnit =
    unit === "minute" ? "minute" : unit === "hour" ? "hour" : unit === "day" ? "day" : "second";
  const formatted = new Intl.NumberFormat(locale, {
    style: "unit",
    unit: intlUnit,
    unitDisplay: "long",
  }).format(safe);
  // Keep Chinese readable as“5 分钟”rather than“5分钟”.
  return formatted.replace(/(\d)(?=\p{Script=Han})/u, "$1 ");
}

function formatDateTime(iso: string, locale: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  return new Intl.DateTimeFormat(locale, {
    month: "numeric",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  }).format(date);
}

function RoutineField({
  id,
  label,
  badge,
  hint,
  children,
}: {
  id: string;
  label: string;
  badge?: string;
  hint?: string;
  children: React.ReactNode;
}) {
  return (
    <div className="flex flex-col gap-1.5">
      <div className="flex items-baseline gap-2">
        <Label htmlFor={id} className="text-caption font-medium text-foreground">
          {label}
        </Label>
        {badge && <span className="text-micro text-muted-foreground">{badge}</span>}
      </div>
      {children}
      {hint && (
        <p id={`${id}-hint`} className="text-micro leading-relaxed text-muted-foreground">
          {hint}
        </p>
      )}
    </div>
  );
}

export function ChatRoomRoutinesDialog({
  open,
  onOpenChange,
  wsId,
  roomId,
  room,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  wsId: string;
  roomId: string;
  room: ChatRoom;
}) {
  const { t } = useT("chat");
  const locale = useLocale();
  const routinesQuery = useQuery({
    ...chatRoomRoutinesOptions(wsId, roomId),
    enabled: open && !!wsId && !!roomId,
  });
  const routineOps = useChatRoomRoutineMutations(roomId);

  const [editingRoutineId, setEditingRoutineId] = useState<string | null>(null);
  const [instruction, setInstruction] = useState("");
  const [name, setName] = useState("");
  const [schedule, setSchedule] = useState<RoutineScheduleDraft>(defaultScheduleDraft);
  const [timezone, setTimezone] = useState(() => resolveDefaultRoutineTimezone());
  const [timezoneTouched, setTimezoneTouched] = useState(false);
  const [targetMode, setTargetMode] = useState<"route" | "members">("route");
  const [agents, setAgents] = useState<string[]>([]);
  const [maxRuns, setMaxRuns] = useState("");
  const [maxRunsPerDay, setMaxRunsPerDay] = useState("");
  const [missedPolicy, setMissedPolicy] = useState<"skip" | "catch_up">("skip");
  const [runs, setRuns] = useState<Record<string, ChatRoomRoutineRun[]>>({});
  const [moreOpen, setMoreOpen] = useState(false);

  const serverDefaultTimezone = routinesQuery.data?.default_timezone;
  const minIntervalSeconds =
    routinesQuery.data?.min_interval_seconds ?? DEFAULT_ROUTINE_MIN_INTERVAL_SECONDS;

  useEffect(() => {
    if (editingRoutineId || timezoneTouched || !serverDefaultTimezone) return;
    setTimezone(resolveDefaultRoutineTimezone(serverDefaultTimezone));
  }, [editingRoutineId, serverDefaultTimezone, timezoneTouched]);

  const resetRoutineForm = useCallback(() => {
    setEditingRoutineId(null);
    setInstruction("");
    setName("");
    setSchedule(defaultScheduleDraft());
    setTimezone(resolveDefaultRoutineTimezone(routinesQuery.data?.default_timezone));
    setTimezoneTouched(false);
    setTargetMode("route");
    setAgents([]);
    setMaxRuns("");
    setMaxRunsPerDay("");
    setMissedPolicy("skip");
    setMoreOpen(false);
  }, [routinesQuery.data?.default_timezone]);

  const startEditRoutine = (routine: ChatRoomRoutine) => {
    setEditingRoutineId(routine.id);
    setInstruction(routine.instruction);
    setName(routine.name ?? "");
    setSchedule(scheduleDraftFromRoutine(routine));
    setTimezone(routine.timezone || resolveDefaultRoutineTimezone(routinesQuery.data?.default_timezone));
    setTimezoneTouched(true);
    setTargetMode(routine.target_mode === "members" ? "members" : "route");
    setAgents(routine.target_agent_ids ?? []);
    setMaxRuns(routine.max_runs ? String(routine.max_runs) : "");
    setMaxRunsPerDay(routine.max_runs_per_day ? String(routine.max_runs_per_day) : "");
    setMissedPolicy(routine.missed_policy === "catch_up" ? "catch_up" : "skip");
    setMoreOpen(false);
  };

  const updateSchedule = (patch: Partial<RoutineScheduleDraft>) => {
    setSchedule((prev) => ({ ...prev, ...patch }));
  };

  const intervalText = (amount: string | number, unit: RoutineIntervalUnit) =>
    formatUnitValue(amount, unit, locale);
  const minIntervalDraft = intervalDraftFromSeconds(minIntervalSeconds);
  const minIntervalText = intervalText(
    minIntervalDraft.intervalAmount,
    minIntervalDraft.intervalUnit,
  );

  const parseLimit = (value: string): number | null | "invalid" => {
    const trimmed = value.trim();
    if (!trimmed) return null;
    const parsed = Number(trimmed);
    return Number.isInteger(parsed) && parsed > 0 ? parsed : "invalid";
  };

  const handleSaveRoutine = async () => {
    if (!instruction.trim()) {
      toast.error(t(($) => $.room.routines.instruction_required));
      return;
    }
    const schedulePayload = buildRoutineSchedulePayload(schedule, minIntervalSeconds);
    if (!schedulePayload.ok) {
      toast.error(
        schedulePayload.reason === "interval"
          ? t(($) => $.room.routines.interval_invalid, {
              min: minIntervalText,
            })
          : t(($) => $.room.routines.cron_invalid),
      );
      return;
    }
    if (targetMode === "members" && agents.length === 0) {
      toast.error(t(($) => $.room.routines.target_members_required));
      return;
    }
    const maxRunsValue = parseLimit(maxRuns);
    const maxRunsPerDayValue = parseLimit(maxRunsPerDay);
    if (maxRunsValue === "invalid" || maxRunsPerDayValue === "invalid") {
      toast.error(t(($) => $.room.routines.limit_invalid));
      return;
    }
    const payload = {
      name: name.trim() || undefined,
      instruction: instruction.trim(),
      ...schedulePayload,
      timezone: timezone.trim() || "UTC",
      target_mode: targetMode,
      target_agent_ids: targetMode === "members" ? agents : [],
      max_runs: maxRunsValue,
      max_runs_per_day: maxRunsPerDayValue,
      missed_policy: missedPolicy,
    };
    try {
      if (editingRoutineId) {
        await routineOps.update.mutateAsync({ routineId: editingRoutineId, data: payload });
        toast.success(t(($) => $.room.routines.update_success));
      } else {
        await routineOps.create.mutateAsync(payload);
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
    if (runs[routineId]) {
      setRuns((prev) => {
        const next = { ...prev };
        delete next[routineId];
        return next;
      });
      return;
    }
    try {
      const list = await api.listChatRoomRoutineRuns(roomId, routineId);
      setRuns((prev) => ({ ...prev, [routineId]: list }));
    } catch (err) {
      toastError(err, t(($) => $.room.routines.runs_failed));
    }
  };

  const members = room.members ?? [];
  const memberName = (agentId: string) =>
    members.find((member) => member.agent_id === agentId)?.name ?? agentId.slice(0, 8);

  const timezoneOptions = useMemo(() => {
    const zones: string[] = [...ROUTINE_TIMEZONES];
    if (timezone && !zones.includes(timezone)) zones.unshift(timezone);
    return zones;
  }, [timezone]);

  const everyIntervalText = (amount: string | number, unit: RoutineIntervalUnit) =>
    t(($) => $.room.routines.every_interval, {
      interval: intervalText(amount, unit),
    });

  const weekdayLabel = (weekday: number): string => {
    switch (weekday) {
      case 0:
        return t(($) => $.room.routines.weekday_0);
      case 1:
        return t(($) => $.room.routines.weekday_1);
      case 2:
        return t(($) => $.room.routines.weekday_2);
      case 3:
        return t(($) => $.room.routines.weekday_3);
      case 4:
        return t(($) => $.room.routines.weekday_4);
      case 5:
        return t(($) => $.room.routines.weekday_5);
      default:
        return t(($) => $.room.routines.weekday_6);
    }
  };

  const cronDraftToSummary = (expr: string, tz: string) => {
    const parsed = parseCronDraft(expr);
    const zoneShort = timezoneShortLabel(tz, locale);
    const wrapped = (text: string) =>
      t(($) => $.room.routines.with_timezone, { schedule: text, timezone: zoneShort });
    if (parsed.mode === "daily") {
      return wrapped(t(($) => $.room.routines.daily_at, { time: parsed.time }));
    }
    if (parsed.mode === "weekly") {
      const weekday = weekdayLabel(Number(parsed.weekday));
      return wrapped(
        t(($) => $.room.routines.weekly_at, { weekday, time: parsed.time }),
      );
    }
    return wrapped(
      t(($) => $.room.routines.cron_at, { cron: parsed.cron || expr }),
    );
  };

  const routineScheduleText = (routine: ChatRoomRoutine): string => {
    if (routine.schedule_type === "cron") {
      return cronDraftToSummary(routine.cron_expression ?? "", routine.timezone || timezone);
    }
    const interval = intervalDraftFromSeconds(routine.interval_seconds ?? 300);
    return everyIntervalText(interval.intervalAmount, interval.intervalUnit);
  };

  const scheduleHint = (() => {
    if (schedule.mode === "interval") {
      return t(($) => $.room.routines.interval_summary_hint, {
        schedule: everyIntervalText(schedule.intervalAmount, schedule.intervalUnit),
        min: minIntervalText,
      });
    }
    if (schedule.mode === "daily") {
      const parsedTime = parseTimeValue(schedule.time) ?? { hour: 9, minute: 0 };
      const time = `${String(parsedTime.hour).padStart(2, "0")}:${String(parsedTime.minute).padStart(2, "0")}`;
      return t(($) => $.room.routines.cron_summary_hint, {
        schedule: t(($) => $.room.routines.with_timezone, {
          schedule: t(($) => $.room.routines.daily_at, { time }),
          timezone: timezoneShortLabel(timezone, locale),
        }),
      });
    }
    if (schedule.mode === "weekly") {
      const parsedTime = parseTimeValue(schedule.time) ?? { hour: 9, minute: 0 };
      const time = `${String(parsedTime.hour).padStart(2, "0")}:${String(parsedTime.minute).padStart(2, "0")}`;
      return t(($) => $.room.routines.cron_summary_hint, {
        schedule: t(($) => $.room.routines.with_timezone, {
          schedule: t(($) => $.room.routines.weekly_at, {
            weekday: weekdayLabel(Number(schedule.weekday)),
            time,
          }),
          timezone: timezoneShortLabel(timezone, locale),
        }),
      });
    }
    return t(($) => $.room.routines.cron_hint);
  })();

  const targetHint =
    targetMode === "members"
      ? t(($) => $.room.routines.target_hint_members)
      : t(($) => $.room.routines.target_hint_route);
  const missedHint =
    missedPolicy === "catch_up"
      ? t(($) => $.room.routines.missed_hint_catch_up)
      : t(($) => $.room.routines.missed_hint_skip);

  const routines = routinesQuery.data?.routines ?? [];
  const isSaving = routineOps.create.isPending || routineOps.update.isPending;

  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen) onOpenChange(false);
      }}
    >
      <DialogContent
        data-testid="room-routines-dialog"
        className="flex max-h-[calc(100%-1rem)] w-[calc(100%-1rem)] flex-col gap-0 overflow-hidden p-0 sm:max-w-xl"
      >
        <DialogHeader className="shrink-0 border-b border-surface-border px-4 py-3 pr-12">
          <DialogTitle>{t(($) => $.room.routines.title)}</DialogTitle>
          <DialogDescription className="text-caption leading-relaxed">
            {t(($) => $.room.routines.description)}
          </DialogDescription>
        </DialogHeader>

        <div className="min-h-0 flex-1 space-y-4 overflow-y-auto overscroll-contain px-4 py-3">
          <form
            className="space-y-3.5 rounded-xl border border-surface-border bg-surface p-3.5"
            onSubmit={(event) => {
              event.preventDefault();
              void handleSaveRoutine();
            }}
          >
            <h3 className="text-caption font-semibold text-foreground">
              {editingRoutineId
                ? t(($) => $.room.routines.edit_title)
                : t(($) => $.room.routines.create_title)}
            </h3>

            <RoutineField
              id="routine-instruction"
              label={t(($) => $.room.routines.instruction_label)}
              badge={t(($) => $.room.routines.required_badge)}
              hint={t(($) => $.room.routines.instruction_hint)}
            >
              <Textarea
                id="routine-instruction"
                aria-describedby="routine-instruction-hint"
                aria-required="true"
                placeholder={t(($) => $.room.routines.instruction_placeholder)}
                className="min-h-20"
                value={instruction}
                onChange={(event) => setInstruction(event.target.value)}
              />
            </RoutineField>

            <RoutineField
              id="routine-schedule-mode"
              label={t(($) => $.room.routines.schedule_label)}
              hint={scheduleHint}
            >
              <div className="space-y-2">
                <select
                  id="routine-schedule-mode"
                  aria-describedby="routine-schedule-mode-hint"
                  className={cn(roomSelectClassName, "w-full")}
                  value={schedule.mode}
                  onChange={(event) => {
                    const mode = event.target.value as RoutineScheduleDraft["mode"];
                    updateSchedule({ mode });
                  }}
                >
                  <option value="interval">{t(($) => $.room.routines.schedule_interval)}</option>
                  <option value="daily">{t(($) => $.room.routines.schedule_daily)}</option>
                  <option value="weekly">{t(($) => $.room.routines.schedule_weekly)}</option>
                  <option value="cron">{t(($) => $.room.routines.schedule_custom_cron)}</option>
                </select>

                {schedule.mode === "interval" && (
                  <div className="flex flex-wrap items-center gap-2 rounded-lg bg-muted/50 px-2.5 py-2">
                    <span className="text-caption text-muted-foreground">
                      {t(($) => $.room.routines.interval_prefix)}
                    </span>
                    <Input
                      id="routine-interval-amount"
                      aria-label={t(($) => $.room.routines.interval_amount_label)}
                      type="number"
                      inputMode="numeric"
                      min={1}
                      step={1}
                      className="h-8 w-20 text-center"
                      value={schedule.intervalAmount}
                      onChange={(event) => updateSchedule({ intervalAmount: event.target.value })}
                    />
                    <select
                      aria-label={t(($) => $.room.routines.interval_unit_label)}
                      className={cn(roomSelectClassName, "w-28")}
                      value={schedule.intervalUnit}
                      onChange={(event) =>
                        updateSchedule({
                          intervalUnit: event.target.value as RoutineIntervalUnit,
                        })
                      }
                    >
                      <option value="minute">{t(($) => $.room.routines.interval_unit_minute)}</option>
                      <option value="hour">{t(($) => $.room.routines.interval_unit_hour)}</option>
                      <option value="day">{t(($) => $.room.routines.interval_unit_day)}</option>
                      {schedule.intervalUnit === "second" && (
                        <option value="second">{t(($) => $.room.routines.interval_unit_second)}</option>
                      )}
                    </select>
                  </div>
                )}

                {(schedule.mode === "daily" || schedule.mode === "weekly") && (
                  <div className="flex flex-wrap items-center gap-2 rounded-lg bg-muted/50 px-2.5 py-2">
                    {schedule.mode === "weekly" && (
                      <>
                        <Label
                          htmlFor="routine-weekday"
                          className="text-caption font-normal text-muted-foreground"
                        >
                          {t(($) => $.room.routines.weekday_label)}
                        </Label>
                        <select
                          id="routine-weekday"
                          className={cn(roomSelectClassName, "w-28")}
                          value={schedule.weekday}
                          onChange={(event) => updateSchedule({ weekday: event.target.value })}
                        >
                          {[1, 2, 3, 4, 5, 6, 0].map((day) => (
                            <option key={day} value={String(day)}>
                              {weekdayLabel(day)}
                            </option>
                          ))}
                        </select>
                      </>
                    )}
                    <Label
                      htmlFor="routine-time"
                      className="text-caption font-normal text-muted-foreground"
                    >
                      {t(($) => $.room.routines.time_label)}
                    </Label>
                    <Input
                      id="routine-time"
                      type="time"
                      className="h-8 w-32"
                      value={schedule.time}
                      onChange={(event) => updateSchedule({ time: event.target.value })}
                    />
                  </div>
                )}

                {schedule.mode === "cron" && (
                  <div className="space-y-1">
                    <Input
                      id="routine-cron"
                      aria-label={t(($) => $.room.routines.cron_label)}
                      aria-describedby="routine-schedule-mode-hint"
                      placeholder={t(($) => $.room.routines.cron_placeholder)}
                      value={schedule.cron}
                      onChange={(event) => updateSchedule({ cron: event.target.value })}
                    />
                  </div>
                )}
              </div>
            </RoutineField>

            <RoutineField
              id="routine-target"
              label={t(($) => $.room.routines.target_label)}
              hint={targetHint}
            >
              <select
                id="routine-target"
                aria-describedby="routine-target-hint"
                className={cn(roomSelectClassName, "w-full")}
                value={targetMode}
                onChange={(event) => {
                  const nextMode = event.target.value === "members" ? "members" : "route";
                  setTargetMode(nextMode);
                  if (nextMode === "route") setAgents([]);
                }}
              >
                <option value="route">{t(($) => $.room.routines.target_route)}</option>
                <option value="members">{t(($) => $.room.routines.target_members)}</option>
              </select>
              {targetMode === "members" && (
                <fieldset
                  aria-label={t(($) => $.room.routines.target_members_label)}
                  className="mt-2 space-y-1.5"
                >
                  <legend className="sr-only">
                    {t(($) => $.room.routines.target_members_label)}
                  </legend>
                  {members.length === 0 ? (
                    <p className="text-micro text-muted-foreground">
                      {t(($) => $.room.routines.target_members_empty)}
                    </p>
                  ) : (
                    <div className="flex flex-wrap gap-1.5">
                      {members.map((member) => {
                        const checked = agents.includes(member.agent_id);
                        return (
                          <label
                            key={member.agent_id}
                            className={cn(
                              "flex cursor-pointer items-center gap-1.5 rounded-full border px-2.5 py-1 text-caption transition-colors",
                              checked
                                ? "border-brand bg-brand/10 text-foreground"
                                : "border-input text-muted-foreground hover:border-ring/70 hover:text-foreground",
                            )}
                          >
                            <Checkbox
                              checked={checked}
                              onCheckedChange={(nextChecked) =>
                                setAgents((prev) =>
                                  nextChecked
                                    ? prev.includes(member.agent_id)
                                      ? prev
                                      : [...prev, member.agent_id]
                                    : prev.filter((id) => id !== member.agent_id),
                                )
                              }
                            />
                            <span>{member.name ?? member.agent_id.slice(0, 8)}</span>
                          </label>
                        );
                      })}
                    </div>
                  )}
                </fieldset>
              )}
            </RoutineField>

            <div className="rounded-xl border border-surface-border bg-surface">
              <button
                type="button"
                aria-label={t(($) => $.room.routines.more_settings)}
                aria-expanded={moreOpen}
                aria-controls="routine-more-settings"
                className="flex w-full items-center justify-between gap-2 rounded-xl px-3 py-2.5 text-left text-caption font-medium text-foreground transition-colors hover:bg-accent/60 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                onClick={() => setMoreOpen((value) => !value)}
              >
                <span className="flex min-w-0 items-center gap-2">
                  <Settings2 className="size-3.5 shrink-0 text-muted-foreground" aria-hidden="true" />
                  <span>{t(($) => $.room.routines.more_settings)}</span>
                  <span className="hidden truncate text-micro font-normal text-muted-foreground sm:inline">
                    {t(($) => $.room.routines.more_settings_hint)}
                  </span>
                </span>
                <ChevronDown
                  className={cn(
                    "size-3.5 shrink-0 text-muted-foreground transition-transform motion-reduce:transition-none",
                    moreOpen && "rotate-180",
                  )}
                  aria-hidden="true"
                />
              </button>

              {moreOpen && (
                <div
                  id="routine-more-settings"
                  className="space-y-3.5 border-t border-surface-border px-3 py-3"
                >
                  <RoutineField
                    id="routine-name"
                    label={t(($) => $.room.routines.name_label)}
                    badge={t(($) => $.room.routines.optional_badge)}
                    hint={t(($) => $.room.routines.name_hint)}
                  >
                    <Input
                      id="routine-name"
                      aria-describedby="routine-name-hint"
                      placeholder={t(($) => $.room.routines.name_placeholder)}
                      value={name}
                      onChange={(event) => setName(event.target.value)}
                    />
                  </RoutineField>

                  <RoutineField
                    id="routine-timezone"
                    label={t(($) => $.room.routines.timezone_label)}
                    hint={t(($) => $.room.routines.timezone_hint)}
                  >
                    <select
                      id="routine-timezone"
                      aria-describedby="routine-timezone-hint"
                      className={cn(roomSelectClassName, "w-full")}
                      value={timezone}
                      onChange={(event) => {
                        setTimezone(event.target.value);
                        setTimezoneTouched(true);
                      }}
                    >
                      {timezoneOptions.map((zone) => (
                        <option key={zone} value={zone}>
                          {timezoneDisplayLabel(zone, locale)}
                        </option>
                      ))}
                    </select>
                  </RoutineField>

                  <RoutineField
                    id="routine-missed"
                    label={t(($) => $.room.routines.missed_label)}
                    hint={missedHint}
                  >
                    <select
                      id="routine-missed"
                      aria-describedby="routine-missed-hint"
                      className={cn(roomSelectClassName, "w-full")}
                      value={missedPolicy}
                      onChange={(event) =>
                        setMissedPolicy(event.target.value === "catch_up" ? "catch_up" : "skip")
                      }
                    >
                      <option value="skip">{t(($) => $.room.routines.missed_skip)}</option>
                      <option value="catch_up">{t(($) => $.room.routines.missed_catch_up)}</option>
                    </select>
                  </RoutineField>

                  <div className="space-y-2">
                    <div className="text-caption font-medium text-foreground">
                      {t(($) => $.room.routines.limits_label)}
                    </div>
                    <div className="grid gap-2 sm:grid-cols-2">
                      <RoutineField
                        id="routine-max-runs"
                        label={t(($) => $.room.routines.max_runs_label)}
                      >
                        <Input
                          id="routine-max-runs"
                          type="number"
                          min={1}
                          step={1}
                          placeholder={t(($) => $.room.routines.max_runs_placeholder)}
                          value={maxRuns}
                          onChange={(event) => setMaxRuns(event.target.value)}
                        />
                      </RoutineField>
                      <RoutineField
                        id="routine-max-runs-per-day"
                        label={t(($) => $.room.routines.max_per_day_label)}
                      >
                        <Input
                          id="routine-max-runs-per-day"
                          type="number"
                          min={1}
                          step={1}
                          placeholder={t(($) => $.room.routines.max_per_day_placeholder)}
                          value={maxRunsPerDay}
                          onChange={(event) => setMaxRunsPerDay(event.target.value)}
                        />
                      </RoutineField>
                    </div>
                    <p className="text-micro leading-relaxed text-muted-foreground">
                      {t(($) => $.room.routines.limits_hint)}
                    </p>
                  </div>
                </div>
              )}
            </div>

            <div className="flex flex-col-reverse gap-2 pt-0.5 sm:flex-row sm:justify-end">
              {editingRoutineId && (
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="w-full sm:w-auto"
                  onClick={resetRoutineForm}
                >
                  {t(($) => $.room.routines.cancel)}
                </Button>
              )}
              <Button
                type="submit"
                size="sm"
                className="w-full sm:w-auto"
                disabled={isSaving}
                aria-busy={isSaving}
              >
                <Plus className="size-3.5" aria-hidden="true" />
                {editingRoutineId
                  ? t(($) => $.room.routines.save)
                  : t(($) => $.room.routines.create_action)}
              </Button>
            </div>
          </form>

          <section className="space-y-2" aria-label={t(($) => $.room.routines.existing_title)}>
            <div className="flex items-center justify-between gap-2">
              <h3 className="text-caption font-semibold text-foreground">
                {t(($) => $.room.routines.existing_title)}
              </h3>
              {routines.length > 0 && (
                <span className="text-micro text-muted-foreground">
                  {t(($) => $.room.routines.existing_count, { count: routines.length })}
                </span>
              )}
            </div>

            {routinesQuery.isLoading && (
              <div className="flex justify-center py-4">
                <Spinner className="size-4" />
              </div>
            )}

            {!routinesQuery.isLoading && routines.length === 0 && (
              <p className="rounded-xl border border-dashed border-surface-border px-3 py-5 text-center text-caption text-muted-foreground">
                {t(($) => $.room.routines.empty)}
              </p>
            )}

            {routines.map((routine) => (
              <article
                key={routine.id}
                data-testid={`room-routine-${routine.id}`}
                className="space-y-2 rounded-xl border border-surface-border bg-surface px-3 py-2.5"
              >
                <div className="min-w-0 space-y-0.5">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className="break-words text-caption font-semibold text-foreground">
                      {routine.name || t(($) => $.room.routines.unnamed)}
                    </span>
                    <span className="rounded-full bg-muted px-1.5 py-0.5 text-micro text-muted-foreground">
                      {routine.status === "active"
                        ? t(($) => $.room.routines.status_active)
                        : t(($) => $.room.routines.status_paused)}
                    </span>
                  </div>
                  <p className="flex items-center gap-1 text-caption text-foreground/80">
                    <Clock className="size-3 shrink-0 text-muted-foreground" aria-hidden="true" />
                    <span>{routineScheduleText(routine)}</span>
                  </p>
                </div>

                <p className="whitespace-pre-wrap break-words text-caption text-muted-foreground">
                  {routine.instruction}
                </p>

                <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-micro text-muted-foreground">
                  <span>
                    {routine.target_mode === "members"
                      ? t(($) => $.room.routines.target_summary_members, {
                          names: (routine.target_agent_ids ?? []).map(memberName).join("、"),
                        })
                      : t(($) => $.room.routines.target_summary_route)}
                  </span>
                  {routine.next_run_at && (
                    <span>
                      {t(($) => $.room.routines.next_run, {
                        time: formatDateTime(routine.next_run_at, locale),
                      })}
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
                  <Button
                    type="button"
                    variant="outline"
                    size="xs"
                    onClick={() => void handleToggleRoutine(routine)}
                  >
                    {routine.status === "active" ? (
                      <>
                        <Pause className="size-3" aria-hidden="true" />
                        {t(($) => $.room.routines.pause)}
                      </>
                    ) : (
                      <>
                        <Play className="size-3" aria-hidden="true" />
                        {t(($) => $.room.routines.resume)}
                      </>
                    )}
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    size="xs"
                    onClick={() => startEditRoutine(routine)}
                  >
                    <Pencil className="size-3" aria-hidden="true" />
                    {t(($) => $.room.routines.edit)}
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    size="xs"
                    aria-expanded={!!runs[routine.id]}
                    onClick={() => void handleLoadRoutineRuns(routine.id)}
                  >
                    <RefreshCw className="size-3" aria-hidden="true" />
                    {t(($) => $.room.routines.runs)}
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="xs"
                    className="text-muted-foreground hover:text-destructive"
                    onClick={() => void handleDeleteRoutine(routine)}
                  >
                    <Trash2 className="size-3" aria-hidden="true" />
                    {t(($) => $.room.routines.delete)}
                  </Button>
                </div>

                {runs[routine.id] && (
                  <div className="space-y-1 rounded-lg bg-muted/50 p-2 text-micro">
                    {runs[routine.id]!.length === 0 && (
                      <div className="text-muted-foreground">
                        {t(($) => $.room.routines.no_runs)}
                      </div>
                    )}
                    {runs[routine.id]!.map((run) => (
                      <div key={run.id} className="flex flex-wrap gap-2">
                        <span>{formatDateTime(run.planned_at, locale)}</span>
                        <span>{run.status}</span>
                        <span>
                          {t(($) => $.room.routines.run_tasks, { count: run.task_count })}
                        </span>
                        {run.error && <span>{run.error}</span>}
                      </div>
                    ))}
                  </div>
                )}
              </article>
            ))}
          </section>
        </div>
      </DialogContent>
    </Dialog>
  );
}
