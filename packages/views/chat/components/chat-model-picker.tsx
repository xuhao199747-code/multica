"use client";

import {
  useMemo,
  useRef,
  useState,
  type PointerEvent as ReactPointerEvent,
} from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Brain,
  Check,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Loader2,
  RefreshCw,
} from "@multica/ui/icons";
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@multica/ui/components/ui/popover";
import { IconButton } from "@multica/ui/components/common/icon-button";
import { Input } from "@multica/ui/components/ui/input";
import { cn } from "@multica/ui/lib/utils";
import {
  refreshRuntimeModels,
  runtimeModelsOptions,
} from "@multica/core/runtimes";
import type {
  Agent,
  AgentRuntime,
  RuntimeModel,
} from "@multica/core/types";
import {
  findModelCapabilityEntry,
  thinkingLevelRequiredForProvider,
} from "../../agents/components/inspector/model-capability";
import { useT } from "../../i18n";

export interface ChatModelSettingsUpdate {
  model?: string | null;
  thinking_level?: string | null;
}

interface ChatModelPickerProps {
  agent: Agent | null;
  runtime: AgentRuntime | null;
  /** Session-level override; null/undefined inherits the agent's model. */
  sessionModel: string | null | undefined;
  /**
   * Session-level effort override; null/undefined inherits the agent's
   * thinking_level, while "" explicitly means "follow the CLI's own config".
   */
  sessionThinkingLevel: string | null | undefined;
  onChange: (update: ChatModelSettingsUpdate) => Promise<void> | void;
  disabled?: boolean;
  /** Non-interactive display: room chats have no per-room model override. */
  readOnly?: boolean;
  /** Tooltip/title explaining why the capsule is read-only. */
  readOnlyHint?: string;
}

const LEVEL_KEYS = new Set([
  "off",
  "minimal",
  "low",
  "medium",
  "high",
  "xhigh",
  "max",
  "ultra",
]);

/**
 * Codex-style model + reasoning-effort control at the bottom-right of the chat
 * composer. Selection is scoped to the current conversation (chat_session
 * columns), not the bound agent, so changing it doesn't reshape other chats or
 * issue runs. The model catalog and effort vocabulary come from the runtime's
 * own discovery response — never guessed or normalised across providers.
 */
export function ChatModelPicker({
  agent,
  runtime,
  sessionModel,
  sessionThinkingLevel,
  onChange,
  disabled,
  readOnly = false,
  readOnlyHint,
}: ChatModelPickerProps) {
  const { t } = useT("chat");
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);
  const [view, setView] = useState<"main" | "models">("main");
  const [search, setSearch] = useState("");

  const runtimeOnline = runtime?.status === "online";
  const runtimeId = runtime?.id ?? agent?.runtime_id ?? null;
  const provider = runtime?.provider ?? "";
  const modelsQuery = useQuery(
    runtimeModelsOptions(runtimeOnline ? runtimeId : null),
  );
  const models = useMemo(
    () => modelsQuery.data?.models ?? [],
    [modelsQuery.data],
  );
  const supported = modelsQuery.data?.supported ?? true;
  const catalog = useMemo<RuntimeModel[] | null>(
    () =>
      modelsQuery.isSuccess && supported
        ? models
        : null,
    [models, modelsQuery.isSuccess, supported],
  );
  const defaultModel = useMemo(
    () => models.find((m) => m.default) ?? models[0],
    [models],
  );
  const inheritedModel = sessionModel ?? agent?.model ?? "";
  const effectiveModelId = inheritedModel || defaultModel?.id || "";
  const modelEntry: RuntimeModel | undefined = effectiveModelId
    ? findModelCapabilityEntry(models, effectiveModelId, provider) ?? {
        id: effectiveModelId,
        label: effectiveModelId,
      }
    : undefined;
  const modelLabel = modelEntry?.label || t(($) => $.model_picker.model_default);
  const effectiveThinking =
    sessionThinkingLevel !== null && sessionThinkingLevel !== undefined
      ? sessionThinkingLevel
      : agent?.thinking_level ?? "";
  const levels = modelEntry?.thinking?.supported_levels ?? [];
  const localizedLevels = useMemo<Record<string, string>>(
    () => ({
      off: t(($) => $.model_picker.level.off),
      minimal: t(($) => $.model_picker.level.minimal),
      low: t(($) => $.model_picker.level.low),
      medium: t(($) => $.model_picker.level.medium),
      high: t(($) => $.model_picker.level.high),
      xhigh: t(($) => $.model_picker.level.xhigh),
      max: t(($) => $.model_picker.level.max),
      ultra: t(($) => $.model_picker.level.ultra),
    }),
    [t],
  );
  const levelLabel = (value: string, catalogLabel?: string) =>
    (LEVEL_KEYS.has(value) && localizedLevels[value]) ||
    catalogLabel ||
    value;
  const effortLabel =
    effectiveThinking !== ""
      ? levelLabel(
          effectiveThinking,
          levels.find((l) => l.value === effectiveThinking)?.label,
        )
      : "";

  const filtered = useMemo(() => {
    const needle = search.trim().toLowerCase();
    if (!needle) return models;
    return models.filter(
      (m) =>
        m.id.toLowerCase().includes(needle) ||
        m.label.toLowerCase().includes(needle),
    );
  }, [models, search]);
  const trimmedSearch = search.trim();
  const exactMatch = models.some(
    (m) => m.id === trimmedSearch || m.label === trimmedSearch,
  );
  const canUseCustom = trimmedSearch.length > 0 && !exactMatch;
  const [dragIndex, setDragIndex] = useState<number | null>(null);
  const sliderRef = useRef<HTMLDivElement | null>(null);
  const dragStateRef = useRef<{ pointerId: number; finalIndex: number } | null>(null);
  const suppressClickUntilRef = useRef(0);

  if (!agent || disabled) return null;

  const resetMenu = (nextOpen: boolean) => {
    setOpen(nextOpen);
    if (!nextOpen) {
      setView("main");
      setSearch("");
    }
  };

  const refresh = () => {
    if (!runtimeId || !runtimeOnline) return;
    void refreshRuntimeModels(queryClient, runtimeId).catch(() => {
      // React Query keeps the error state; a failed manual refresh must not
      // surface as an unhandled rejection.
    });
  };

  const selectModel = async (id: string) => {
    const update: ChatModelSettingsUpdate = { model: id };
    if (catalog) {
      const entry = findModelCapabilityEntry(catalog, id, provider);
      if (entry) {
        const nextLevels = entry.thinking?.supported_levels ?? [];
        const supportedCurrent =
          effectiveThinking !== "" &&
          nextLevels.some((level) => level.value === effectiveThinking);
        const needsDefault = thinkingLevelRequiredForProvider(provider);
        if (effectiveThinking !== "" && !supportedCurrent) {
          update.thinking_level = entry.thinking?.default_level ?? "";
        } else if (!effectiveThinking && needsDefault) {
          const fallback =
            entry.thinking?.default_level ?? nextLevels[0]?.value;
          if (fallback) update.thinking_level = fallback;
        }
      }
    }
    setView("main");
    setSearch("");
    await onChange(update);
  };

  const selectEffort = async (value: string) => {
    const update: ChatModelSettingsUpdate = { thinking_level: value };
    // Providers like zcode require an explicit model before an effort token
    // is launchable. Pin the resolved default model when neither the session
    // nor the agent named one.
    if (value !== "" && inheritedModel === "" && effectiveModelId !== "") {
      update.model = effectiveModelId;
    }
    await onChange(update);
  };

  const triggerAria = effortLabel
    ? t(($) => $.model_picker.trigger_aria, {
        model: modelLabel,
        effort: effortLabel,
      })
    : t(($) => $.model_picker.trigger_aria_no_effort, { model: modelLabel });

  if (readOnly) {
    return (
      <span
        data-slot="chat-model-picker"
        data-readonly="true"
        aria-label={triggerAria}
        title={readOnlyHint ?? triggerAria}
        className="flex h-7 max-w-[10rem] min-w-0 cursor-default items-center gap-1.5 rounded-full border border-border/80 bg-background/80 px-2.5 text-caption text-muted-foreground sm:max-w-[15rem]"
      >
        <span className="min-w-0 truncate font-medium text-foreground">
          {modelLabel}
        </span>
        {effortLabel && (
          <>
            <span aria-hidden="true" className="text-border">
              ·
            </span>
            <span className="shrink-0">{effortLabel}</span>
          </>
        )}
      </span>
    );
  }

  const selectedIndex = levels.findIndex((l) => l.value === effectiveThinking);
  const isAutoEffort = effectiveThinking === "";
  const showEffortSlider = levels.length > 0;
  const displayIndex = dragIndex ?? selectedIndex;
  const draggedLevel = dragIndex !== null ? levels[dragIndex] : undefined;
  const displayEffortLabel = draggedLevel
    ? levelLabel(draggedLevel.value, draggedLevel.label)
    : effortLabel || t(($) => $.model_picker.effort_default);

  // Map a pointer's clientX across the rail to the nearest discrete level so
  // the slider can be dragged from any point (including the thumb).
  const levelIndexFromPointer = (clientX: number) => {
    if (levels.length === 0) return null;
    const el = sliderRef.current;
    if (!el) return null;
    const rect = el.getBoundingClientRect();
    // Stops sit 1.25rem inside the rail so the 40px thumb clears the pill ends.
    const inset = 20;
    const usable = rect.width - inset * 2;
    if (usable <= 0) return 0;
    const ratio = Math.min(1, Math.max(0, (clientX - rect.left - inset) / usable));
    if (levels.length <= 1) return 0;
    return Math.round(ratio * (levels.length - 1));
  };

  const startEffortDrag = (event: ReactPointerEvent<HTMLDivElement>) => {
    if (event.pointerType === "mouse" && event.button !== 0) return;
    const index = levelIndexFromPointer(event.clientX);
    if (index === null) return;
    const pointerId = event.pointerId ?? 0;
    dragStateRef.current = { pointerId, finalIndex: index };
    event.currentTarget.setPointerCapture?.(pointerId);
    setDragIndex(index);
  };

  const moveEffortDrag = (event: ReactPointerEvent<HTMLDivElement>) => {
    const drag = dragStateRef.current;
    if (!drag || drag.pointerId !== (event.pointerId ?? 0)) return;
    const index = levelIndexFromPointer(event.clientX);
    if (index === null || index === drag.finalIndex) return;
    drag.finalIndex = index;
    setDragIndex(index);
  };

  const finishEffortDrag = (event: ReactPointerEvent<HTMLDivElement>) => {
    const drag = dragStateRef.current;
    if (!drag || drag.pointerId !== (event.pointerId ?? 0)) return;
    dragStateRef.current = null;
    setDragIndex(null);
    event.currentTarget.releasePointerCapture?.(drag.pointerId);
    // The browser follows pointerup with a click on the stop button; commit
    // once here and swallow that trailing click.
    suppressClickUntilRef.current = Date.now() + 300;
    const level = levels[drag.finalIndex];
    if (level && level.value !== effectiveThinking) void selectEffort(level.value);
  };

  const cancelEffortDrag = (event: ReactPointerEvent<HTMLDivElement>) => {
    const drag = dragStateRef.current;
    if (!drag || drag.pointerId !== (event.pointerId ?? 0)) return;
    dragStateRef.current = null;
    setDragIndex(null);
    event.currentTarget.releasePointerCapture?.(drag.pointerId);
  };

  // Circular controls are sliders/radios (allowed shape exceptions); keep the
  // classes out of JSX attributes so the round-control lint sees intent.
  const effortStopClass =
    "absolute top-1/2 z-10 flex h-10 w-10 -translate-x-1/2 -translate-y-1/2 items-center justify-center rounded-full focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring";
  const effortAutoClass = cn(
    "flex h-8 w-8 shrink-0 items-center justify-center rounded-full border text-title-sm leading-none transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
    isAutoEffort && dragIndex === null
      ? "border-brand bg-brand text-brand-foreground"
      : "border-border bg-brand-foreground text-brand hover:bg-accent hover:text-foreground",
  );

  return (
    <Popover open={open} onOpenChange={resetMenu}>
      <PopoverTrigger
        type="button"
        aria-label={triggerAria}
        title={triggerAria}
        className={cn(
          "group flex h-7 max-w-[10rem] min-w-0 items-center gap-1.5 rounded-full border border-border/80 bg-background/80 px-2.5 text-caption text-muted-foreground transition-colors hover:bg-accent hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring sm:max-w-[15rem]",
          open && "bg-accent text-foreground",
        )}
      >
        <span className="min-w-0 truncate font-medium text-foreground">
          {modelLabel}
        </span>
        {effortLabel && (
          <>
            <span aria-hidden="true" className="text-border">
              ·
            </span>
            <span className="shrink-0">{effortLabel}</span>
          </>
        )}
        <ChevronDown
          className={cn(
            "h-3.5 w-3.5 shrink-0 text-muted-foreground transition-transform",
            open && "rotate-180",
          )}
          aria-hidden="true"
        />
      </PopoverTrigger>
      <PopoverContent
        align="end"
        side="top"
        sideOffset={8}
        className="w-80 max-w-[calc(100vw-1.5rem)] gap-0 overflow-hidden p-0"
      >
        {view === "main" ? (
          <>
            <div className="flex flex-col items-center gap-1 px-3 pt-3.5 pb-1 text-center">
              <span
                className={cn(
                  "flex items-center gap-1.5 text-title-sm font-semibold",
                  effectiveThinking !== "" || dragIndex !== null
                    ? "text-brand"
                    : "text-muted-foreground",
                )}
              >
                {displayEffortLabel}
              </span>
              <button
                type="button"
                onClick={() => setView("models")}
                className="flex max-w-full items-center gap-0.5 rounded-md px-1.5 py-0.5 text-caption text-muted-foreground transition-colors hover:bg-accent hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                aria-label={t(($) => $.model_picker.section_model)}
              >
                <span className="truncate">{modelLabel}</span>
                <ChevronRight className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
              </button>
            </div>

            {showEffortSlider ? (
              <div className="flex items-center gap-3 px-3 pt-1 pb-3.5">
                <div
                  ref={sliderRef}
                  role="radiogroup"
                  aria-label={t(($) => $.model_picker.effort_label)}
                  className="relative mx-2 h-8 flex-1 cursor-pointer touch-none select-none"
                  onPointerDown={startEffortDrag}
                  onPointerMove={moveEffortDrag}
                  onPointerUp={finishEffortDrag}
                  onPointerCancel={cancelEffortDrag}
                >
                  <div className="absolute inset-0 rounded-full bg-muted" />
                  {displayIndex >= 0 && (
                    <div
                      className={cn(
                        "absolute inset-y-0 left-0 rounded-full bg-brand",
                        dragIndex === null &&
                          "transition-[width] duration-150 motion-reduce:transition-none",
                      )}
                      style={{
                        width: `calc(1.25rem + (100% - 2.5rem) * ${
                          levels.length <= 1
                            ? 1
                            : displayIndex / (levels.length - 1)
                        })`,
                      }}
                    />
                  )}
                  {levels.map((level, index) => {
                    const checked = level.value === effectiveThinking;
                    const visualActive = displayIndex === index;
                    const ratio =
                      levels.length <= 1
                        ? 0.5
                        : index / (levels.length - 1);
                    const left = `calc(1.25rem + (100% - 2.5rem) * ${ratio})`;
                    const inFill = displayIndex >= 0 && index <= displayIndex;
                    const label = levelLabel(level.value, level.label);
                    return (
                      <button
                        key={level.value}
                        type="button"
                        role="radio"
                        aria-checked={checked}
                        aria-label={label}
                        title={level.description || label}
                        onClick={() => {
                          if (Date.now() < suppressClickUntilRef.current) return;
                          void selectEffort(level.value);
                        }}
                        className={effortStopClass}
                        style={{ left }}
                      >
                        {visualActive ? (
                          <span className="h-10 w-10 rounded-full bg-brand-foreground shadow-surface" />
                        ) : (
                          <span
                            className={cn(
                              "h-1.5 w-1.5 rounded-full transition-colors",
                              inFill
                                ? "bg-brand-foreground/70"
                                : "bg-muted-foreground/40",
                            )}
                          />
                        )}
                      </button>
                    );
                  })}
                </div>
                <button
                  type="button"
                  role="radio"
                  aria-checked={isAutoEffort}
                  aria-label={t(($) => $.model_picker.auto_tooltip)}
                  title={t(($) => $.model_picker.auto_tooltip)}
                  onClick={() => void selectEffort("")}
                  className={effortAutoClass}
                >
                  ∞
                </button>
              </div>
            ) : (
              <div className="px-3 pb-3.5 text-center">
                <p className="text-caption text-muted-foreground">
                  {t(($) => $.model_picker.no_effort_support)}
                </p>
                {effectiveThinking !== "" && (
                  <button
                    type="button"
                    onClick={() => void selectEffort("")}
                    className="mt-2 rounded-md border border-border px-2.5 py-1 text-caption text-muted-foreground transition-colors hover:bg-accent hover:text-foreground"
                  >
                    {t(($) => $.model_picker.effort_default)}
                  </button>
                )}
              </div>
            )}
          </>
        ) : (
          <div className="flex max-h-96 flex-col">
            <div className="flex items-center gap-1 border-b border-border p-1.5">
              <IconButton
                type="button"
                variant="ghost"
                size="icon-sm"
                label={t(($) => $.model_picker.back)}
                onClick={() => {
                  setView("main");
                  setSearch("");
                }}
              >
                <ChevronLeft />
              </IconButton>
              <Input
                autoFocus
                name="chat-model-search"
                autoComplete="off"
                aria-label={t(($) => $.model_picker.model_search_placeholder)}
                placeholder={t(($) => $.model_picker.model_search_placeholder)}
                value={search}
                onChange={(event) => setSearch(event.target.value)}
                className="h-7 min-w-0 flex-1 text-caption"
              />
              <IconButton
                type="button"
                variant="ghost"
                size="icon-sm"
                label={t(($) => $.model_picker.refresh)}
                onClick={refresh}
                disabled={!runtimeOnline || !runtimeId || modelsQuery.isFetching}
              >
                <RefreshCw
                  className={
                    modelsQuery.isFetching
                      ? "animate-spin motion-reduce:animate-none"
                      : undefined
                  }
                  aria-hidden="true"
                />
              </IconButton>
            </div>
            <div className="max-h-64 overflow-y-auto p-1">
              {modelsQuery.isLoading && (
                <div className="flex items-center gap-2 px-2 py-3 text-caption text-muted-foreground">
                  <Loader2
                    className="h-3.5 w-3.5 animate-spin motion-reduce:animate-none"
                    aria-hidden="true"
                  />
                  {t(($) => $.model_picker.model_discovering)}
                </div>
              )}
              {modelsQuery.isError && (
                <div className="px-2 py-2 text-caption text-warning">
                  {t(($) => $.model_picker.model_discovery_failed)}
                </div>
              )}
              {!modelsQuery.isLoading && !supported && (
                <div className="px-2 py-2 text-caption text-muted-foreground">
                  {t(($) => $.model_picker.model_managed_by_runtime)}
                </div>
              )}
              {supported &&
                filtered.map((model) => {
                  const selected = model.id === effectiveModelId;
                  return (
                    <button
                      key={model.id}
                      type="button"
                      onClick={() => void selectModel(model.id)}
                      className={cn(
                        "flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-caption transition-colors hover:bg-accent focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
                        selected && "bg-accent/60",
                      )}
                    >
                      <span className="min-w-0 flex-1">
                        <span className="block truncate font-medium text-foreground">
                          {model.label}
                        </span>
                        {model.label !== model.id && (
                          <span className="block truncate font-mono text-micro text-muted-foreground">
                            {model.id}
                          </span>
                        )}
                      </span>
                      {selected && (
                        <Check className="h-3.5 w-3.5 shrink-0 text-brand" aria-hidden="true" />
                      )}
                    </button>
                  );
                })}
              {supported && canUseCustom && (
                <button
                  type="button"
                  onClick={() => void selectModel(trimmedSearch)}
                  className="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-caption transition-colors hover:bg-accent focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                >
                  <Brain className="h-3.5 w-3.5 shrink-0 text-muted-foreground" aria-hidden="true" />
                  <span className="min-w-0 truncate">
                    {t(($) => $.model_picker.use_custom_model, {
                      model: trimmedSearch,
                    })}
                  </span>
                </button>
              )}
              {supported &&
                !modelsQuery.isLoading &&
                filtered.length === 0 &&
                !canUseCustom &&
                !modelsQuery.isError && (
                  <div className="px-2 py-3 text-center text-caption text-muted-foreground">
                    {t(($) => $.model_picker.model_empty)}
                  </div>
                )}
            </div>
          </div>
        )}
      </PopoverContent>
    </Popover>
  );
}
