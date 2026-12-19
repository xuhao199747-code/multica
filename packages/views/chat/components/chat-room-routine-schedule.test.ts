import { describe, expect, it } from "vitest";
import {
  buildRoutineSchedulePayload,
  defaultScheduleDraft,
  intervalDraftFromSeconds,
  parseCronDraft,
  resolveDefaultRoutineTimezone,
  scheduleDraftFromRoutine,
  timezoneDisplayLabel,
} from "./chat-room-routine-schedule";

describe("chat-room routine schedule helpers", () => {
  it("converts between seconds and human-friendly interval units", () => {
    expect(intervalDraftFromSeconds(300)).toEqual({
      intervalAmount: "5",
      intervalUnit: "minute",
    });
    expect(intervalDraftFromSeconds(7200)).toEqual({
      intervalAmount: "2",
      intervalUnit: "hour",
    });
    expect(intervalDraftFromSeconds(86400)).toEqual({
      intervalAmount: "1",
      intervalUnit: "day",
    });
    expect(intervalDraftFromSeconds(185)).toEqual({
      intervalAmount: "185",
      intervalUnit: "second",
    });
  });

  it("builds interval payloads and enforces the server minimum", () => {
    expect(buildRoutineSchedulePayload(defaultScheduleDraft())).toEqual({
      ok: true,
      schedule_type: "interval",
      interval_seconds: 300,
    });
    expect(
      buildRoutineSchedulePayload({ ...defaultScheduleDraft(), intervalAmount: "2" }),
    ).toEqual({ ok: false, reason: "interval" });
    expect(
      buildRoutineSchedulePayload({
        ...defaultScheduleDraft(),
        intervalAmount: "1",
        intervalUnit: "hour",
      }),
    ).toEqual({ ok: true, schedule_type: "interval", interval_seconds: 3600 });
  });

  it("round-trips daily and weekly cron schedules while leaving custom cron raw", () => {
    expect(parseCronDraft("0 9 * * *")).toMatchObject({ mode: "daily", time: "09:00" });
    expect(parseCronDraft("30 18 * * 1")).toMatchObject({
      mode: "weekly",
      time: "18:30",
      weekday: "1",
    });
    expect(parseCronDraft("0 9 * * 7")).toMatchObject({ mode: "weekly", weekday: "0" });
    expect(parseCronDraft("*/15 * * * *")).toMatchObject({
      mode: "cron",
      cron: "*/15 * * * *",
    });
    expect(
      buildRoutineSchedulePayload({ ...defaultScheduleDraft(), mode: "daily", time: "18:30" }),
    ).toEqual({ ok: true, schedule_type: "cron", cron_expression: "30 18 * * *" });
    expect(
      buildRoutineSchedulePayload({
        ...defaultScheduleDraft(),
        mode: "weekly",
        weekday: "5",
        time: "08:05",
      }),
    ).toEqual({ ok: true, schedule_type: "cron", cron_expression: "5 8 * * 5" });
    expect(
      buildRoutineSchedulePayload({ ...defaultScheduleDraft(), mode: "cron", cron: "0 9 * *" }),
    ).toEqual({ ok: false, reason: "cron" });
  });

  it("loads existing routines into readable draft modes", () => {
    expect(
      scheduleDraftFromRoutine({
        schedule_type: "interval",
        interval_seconds: 600,
        cron_expression: undefined,
      }),
    ).toMatchObject({ mode: "interval", intervalAmount: "10", intervalUnit: "minute" });
    expect(
      scheduleDraftFromRoutine({
        schedule_type: "cron",
        interval_seconds: 0,
        cron_expression: "0 9 * * *",
      }),
    ).toMatchObject({ mode: "daily", time: "09:00" });
    expect(
      scheduleDraftFromRoutine({
        schedule_type: "cron",
        interval_seconds: 0,
        cron_expression: "0 9 1 * *",
      }),
    ).toMatchObject({ mode: "cron", cron: "0 9 1 * *" });
  });

  it("shows a readable default timezone instead of raw UTC", () => {
    expect(timezoneDisplayLabel("Asia/Shanghai", "zh-Hans")).toBe(
      "北京时间（Asia/Shanghai）",
    );
    expect(timezoneDisplayLabel("UTC", "en")).toBe("UTC (UTC)");
    expect(resolveDefaultRoutineTimezone("UTC")).not.toBe("UTC");
    expect(resolveDefaultRoutineTimezone("America/New_York")).toBe("America/New_York");
  });
});
