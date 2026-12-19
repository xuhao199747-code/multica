import type { ChatRoomRoutine } from "@multica/core/types";

/**
 * Presentation state for the group routine form. The server only understands
 * two schedule shapes (`interval` seconds and 5-field `cron`); the dialog
 * exposes human-friendly modes and converts them back here.
 */
export type RoutineScheduleMode = "interval" | "daily" | "weekly" | "cron";
export type RoutineIntervalUnit = "minute" | "hour" | "day" | "second";

export interface RoutineScheduleDraft {
  mode: RoutineScheduleMode;
  intervalAmount: string;
  intervalUnit: RoutineIntervalUnit;
  /** HH:mm in local wall-clock form, used by daily/weekly modes. */
  time: string;
  /** Cron day-of-week: 0 = Sunday … 6 = Saturday. */
  weekday: string;
  cron: string;
}

export const DEFAULT_ROUTINE_INTERVAL_SECONDS = 300;
export const DEFAULT_ROUTINE_MIN_INTERVAL_SECONDS = 180;
export const DEFAULT_ROUTINE_TIME = "09:00";
export const DEFAULT_ROUTINE_WEEKDAY = "1";
export const DEFAULT_ROUTINE_CRON = "0 9 * * *";

const UNIT_SECONDS: Record<RoutineIntervalUnit, number> = {
  second: 1,
  minute: 60,
  hour: 3600,
  day: 86400,
};

function pad2(value: number): string {
  return String(value).padStart(2, "0");
}

export function defaultScheduleDraft(): RoutineScheduleDraft {
  return {
    mode: "interval",
    intervalAmount: "5",
    intervalUnit: "minute",
    time: DEFAULT_ROUTINE_TIME,
    weekday: DEFAULT_ROUTINE_WEEKDAY,
    cron: DEFAULT_ROUTINE_CRON,
  };
}

export function intervalDraftFromSeconds(
  seconds: number,
): Pick<RoutineScheduleDraft, "intervalAmount" | "intervalUnit"> {
  const value =
    Number.isFinite(seconds) && seconds > 0
      ? Math.round(seconds)
      : DEFAULT_ROUTINE_INTERVAL_SECONDS;
  if (value % UNIT_SECONDS.day === 0) {
    return { intervalAmount: String(value / UNIT_SECONDS.day), intervalUnit: "day" };
  }
  if (value % UNIT_SECONDS.hour === 0) {
    return { intervalAmount: String(value / UNIT_SECONDS.hour), intervalUnit: "hour" };
  }
  if (value % UNIT_SECONDS.minute === 0) {
    return { intervalAmount: String(value / UNIT_SECONDS.minute), intervalUnit: "minute" };
  }
  return { intervalAmount: String(value), intervalUnit: "second" };
}

/**
 * Recognise the two common cron shapes the form can show without jargon
 * ("0 9 * * *" and "30 8 * * 1"); anything else stays a raw crop expression.
 */
export function parseCronDraft(
  expression: string,
): Pick<RoutineScheduleDraft, "mode" | "time" | "weekday" | "cron"> {
  const raw = expression.trim();
  const fields = raw.split(/\s+/);
  if (fields.length === 5) {
    const [minuteField, hourField, dom, month, dow] = fields;
    if (/^\d{1,2}$/.test(minuteField!) && /^\d{1,2}$/.test(hourField!)) {
      const minute = Number(minuteField);
      const hour = Number(hourField);
      if (minute < 60 && hour < 24) {
        const time = `${pad2(hour)}:${pad2(minute)}`;
        if (dom === "*" && month === "*" && dow === "*") {
          return { mode: "daily", time, weekday: DEFAULT_ROUTINE_WEEKDAY, cron: raw };
        }
        if (dom === "*" && month === "*" && /^[0-7]$/.test(dow!)) {
          return {
            mode: "weekly",
            time,
            weekday: String(Number(dow) % 7),
            cron: raw,
          };
        }
      }
    }
  }
  return {
    mode: "cron",
    time: DEFAULT_ROUTINE_TIME,
    weekday: DEFAULT_ROUTINE_WEEKDAY,
    cron: raw || DEFAULT_ROUTINE_CRON,
  };
}

export function scheduleDraftFromRoutine(
  routine: Pick<ChatRoomRoutine, "schedule_type" | "interval_seconds" | "cron_expression">,
): RoutineScheduleDraft {
  const base = defaultScheduleDraft();
  if (routine.schedule_type === "cron") {
    return {
      ...base,
      ...parseCronDraft(routine.cron_expression ?? DEFAULT_ROUTINE_CRON),
    };
  }
  return {
    ...base,
    mode: "interval",
    ...intervalDraftFromSeconds(routine.interval_seconds ?? DEFAULT_ROUTINE_INTERVAL_SECONDS),
  };
}

export function parseTimeValue(time: string): { hour: number; minute: number } | null {
  const match = /^(\d{1,2}):(\d{2})$/.exec(time.trim());
  if (!match) return null;
  const hour = Number(match[1]);
  const minute = Number(match[2]);
  if (hour > 23 || minute > 59) return null;
  return { hour, minute };
}

export type RoutineSchedulePayload =
  | { ok: true; schedule_type: "interval"; interval_seconds: number }
  | { ok: true; schedule_type: "cron"; cron_expression: string }
  | { ok: false; reason: "interval" | "cron" };

export function buildRoutineSchedulePayload(
  draft: RoutineScheduleDraft,
  minIntervalSeconds = DEFAULT_ROUTINE_MIN_INTERVAL_SECONDS,
): RoutineSchedulePayload {
  if (draft.mode === "interval") {
    const amount = Number(draft.intervalAmount);
    if (!draft.intervalAmount.trim() || !Number.isInteger(amount) || amount <= 0) {
      return { ok: false, reason: "interval" };
    }
    const seconds = amount * UNIT_SECONDS[draft.intervalUnit];
    if (seconds < minIntervalSeconds) {
      return { ok: false, reason: "interval" };
    }
    return { ok: true, schedule_type: "interval", interval_seconds: seconds };
  }
  if (draft.mode === "cron") {
    const expression = draft.cron.trim();
    if (expression.split(/\s+/).filter(Boolean).length !== 5) {
      return { ok: false, reason: "cron" };
    }
    return { ok: true, schedule_type: "cron", cron_expression: expression };
  }
  const time = parseTimeValue(draft.time);
  if (!time) return { ok: false, reason: "cron" };
  if (draft.mode === "daily") {
    return {
      ok: true,
      schedule_type: "cron",
      cron_expression: `${time.minute} ${time.hour} * * *`,
    };
  }
  if (!/^[0-6]$/.test(draft.weekday)) return { ok: false, reason: "cron" };
  return {
    ok: true,
    schedule_type: "cron",
    cron_expression: `${time.minute} ${time.hour} * * ${draft.weekday}`,
  };
}

export function intervalSecondsForDraft(
  draft: Pick<RoutineScheduleDraft, "intervalAmount" | "intervalUnit">,
): number | null {
  const amount = Number(draft.intervalAmount);
  if (!draft.intervalAmount.trim() || !Number.isInteger(amount) || amount <= 0) return null;
  return amount * UNIT_SECONDS[draft.intervalUnit];
}

export const ROUTINE_TIMEZONES = [
  "Asia/Shanghai",
  "Asia/Hong_Kong",
  "Asia/Tokyo",
  "Asia/Singapore",
  "Europe/London",
  "Europe/Berlin",
  "America/New_York",
  "America/Los_Angeles",
  "UTC",
] as const;

const TIMEZONE_NAMES: Record<string, { zh: string; en: string }> = {
  "Asia/Shanghai": { zh: "北京时间", en: "Beijing time" },
  "Asia/Hong_Kong": { zh: "香港时间", en: "Hong Kong time" },
  "Asia/Tokyo": { zh: "东京时间", en: "Tokyo time" },
  "Asia/Singapore": { zh: "新加坡时间", en: "Singapore time" },
  "Europe/London": { zh: "伦敦时间", en: "London time" },
  "Europe/Berlin": { zh: "柏林时间", en: "Berlin time" },
  "America/New_York": { zh: "纽约时间", en: "New York time" },
  "America/Los_Angeles": { zh: "洛杉矶时间", en: "Los Angeles time" },
  UTC: { zh: "协调世界时", en: "UTC" },
};

function isUtcLike(timezone: string): boolean {
  return timezone === "UTC" || timezone === "Etc/UTC" || timezone === "GMT";
}

export function timezoneDisplayLabel(timezone: string, locale: string): string {
  const names = TIMEZONE_NAMES[timezone];
  if (!names) return timezone;
  return locale.toLowerCase().startsWith("zh")
    ? `${names.zh}（${timezone}）`
    : `${names.en} (${timezone})`;
}

export function timezoneShortLabel(timezone: string, locale: string): string {
  const names = TIMEZONE_NAMES[timezone];
  if (!names) return timezone;
  return locale.toLowerCase().startsWith("zh") ? names.zh : names.en;
}

/**
 * New routines should show a readable local zone instead of the server's raw
 * UTC default. Respect an explicit server default when it is not UTC.
 */
export function resolveDefaultRoutineTimezone(serverDefault?: string | null): string {
  const server = serverDefault?.trim();
  if (server && !isUtcLike(server)) return server;
  try {
    const local = Intl.DateTimeFormat().resolvedOptions().timeZone;
    if (local && !isUtcLike(local)) return local;
  } catch {
    // Fall through to the friendliest default for this workspace.
  }
  return "Asia/Shanghai";
}
