"use client";

import { useEffect, useMemo, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { Badge } from "@multica/ui/components/ui/badge";
import { Button } from "@multica/ui/components/ui/button";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@multica/ui/components/ui/select";
import { Switch } from "@multica/ui/components/ui/switch";
import { api } from "@multica/core/api";
import { useCurrentWorkspace } from "@multica/core/paths";
import { agentListOptions, workspaceKeys } from "@multica/core/workspace/queries";
import type { Agent, ChatRoomDutyAgentStatus, Workspace } from "@multica/core/types";
import { useT } from "../../i18n";
import { SettingsCard, SettingsRow, SettingsSection } from "./settings-layout";

const NONE = "__none__";

function isAgentList(value: unknown): value is Agent[] {
  return Array.isArray(value);
}

function isDutyStatus(value: unknown): value is ChatRoomDutyAgentStatus {
  return !!value && typeof value === "object" && !Array.isArray(value) && "available" in value;
}

/**
 * Workspace setting for the background "duty agent" that runs hidden group
 * chat routing and memory/summary tasks on its own runtime. Model and
 * credentials follow the chosen agent/runtime; this section never accepts an
 * API key, base URL or model name.
 */
export function ChatRoomDutyAgentSection({ canManage }: { canManage: boolean }) {
  const { t } = useT("settings");
  const workspace = useCurrentWorkspace();
  const wsId = workspace?.id ?? "";
  const qc = useQueryClient();

  const agentsQuery = useQuery({ ...agentListOptions(wsId), enabled: !!wsId });
  const statusQuery = useQuery({
    queryKey: ["chat-room-duty-agent", wsId],
    queryFn: () => api.getChatRoomDutyAgent(wsId),
    enabled: !!wsId,
    refetchInterval: 30_000,
  });

  const agents = isAgentList(agentsQuery.data) ? agentsQuery.data : [];
  const status = isDutyStatus(statusQuery.data) ? statusQuery.data : undefined;

  const [agentId, setAgentId] = useState("");
  const [enabled, setEnabled] = useState(false);
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    if (status) {
      setAgentId(status.agent_id || "");
      setEnabled(!!status.enabled);
    }
  }, [status?.agent_id, status?.enabled]);

  const options = useMemo(
    () => [
      { value: NONE, label: t(($) => $.workspace.chat_room_duty_agent_placeholder) },
      ...agents
        .filter((agent) => !agent.archived_at)
        .map((agent) => ({ value: agent.id, label: agent.name })),
    ],
    [agents, t],
  );
  const value = agentId && options.some((option) => option.value === agentId) ? agentId : NONE;
  const label = t(($) => $.workspace.chat_room_duty_agent_label);

  const reason = !status
    ? ""
    : status.fallback_reason === "offline"
      ? t(($) => $.workspace.chat_room_duty_status_offline)
      : status.fallback_reason === "unsupported_runtime"
        ? t(($) => $.workspace.chat_room_duty_status_unsupported)
        : status.fallback_reason === "no_agent"
          ? t(($) => $.workspace.chat_room_duty_status_no_agent)
          : status.fallback_reason === "disabled"
            ? t(($) => $.workspace.chat_room_duty_status_disabled)
            : status.fallback_reason
              ? t(($) => $.workspace.chat_room_duty_status_unavailable)
              : "";

  const save = async () => {
    if (!wsId) return;
    setSaving(true);
    try {
      const updated = await api.updateChatRoomDutyAgent(wsId, {
        agent_id: agentId,
        enabled: agentId ? enabled : false,
      });
      qc.setQueryData(["chat-room-duty-agent", wsId], updated);
      // Keep the workspace settings cache in sync immediately: another
      // workspace-settings save merges from this cached object and would
      // otherwise overwrite the just-saved duty keys with stale values.
      qc.setQueryData<Workspace[]>(workspaceKeys.list(), (old) =>
        old?.map((ws) =>
          ws.id === wsId
            ? {
                ...ws,
                settings: {
                  ...(ws.settings ?? {}),
                  chat_room_duty_agent_id: updated.agent_id || "",
                  chat_room_duty_agent_enabled: !!updated.enabled,
                },
              }
            : ws,
        ),
      );
      void qc.invalidateQueries({ queryKey: workspaceKeys.list() });
      setEnabled(updated.enabled);
      setAgentId(updated.agent_id || "");
      toast.success(t(($) => $.workspace.chat_room_duty_saved));
    } catch (error) {
      toast.error(
        error instanceof Error && error.message
          ? error.message
          : t(($) => $.workspace.chat_room_duty_save_failed),
      );
    } finally {
      setSaving(false);
    }
  };

  const dirty =
    !!status && (agentId !== (status.agent_id || "") || enabled !== !!status.enabled || (!agentId && status.enabled));

  return (
    <SettingsSection
      anchor="chat-room-duty-agent"
      title={t(($) => $.workspace.chat_room_duty_title)}
      description={t(($) => $.workspace.chat_room_duty_description)}
    >
      <SettingsCard>
        <SettingsRow
          label={label}
          description={t(($) => $.workspace.chat_room_duty_model_hint)}
          size="select"
        >
          <Select
            items={options}
            value={value}
            disabled={!canManage || saving}
            onValueChange={(next) => {
              if (!next) return;
              if (next === NONE) {
                setAgentId("");
                setEnabled(false);
              } else {
                setAgentId(next);
              }
            }}
          >
            <SelectTrigger size="sm" className="w-full" aria-label={label}>
              <SelectValue>
                {options.find((option) => option.value === value)?.label}
              </SelectValue>
            </SelectTrigger>
            <SelectContent align="end">
              {options.map((option) => (
                <SelectItem key={option.value} value={option.value}>
                  {option.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </SettingsRow>

        <SettingsRow
          label={t(($) => $.workspace.chat_room_duty_enable_label)}
          description={t(($) => $.workspace.chat_room_duty_enable_hint)}
        >
          <Switch
            checked={enabled && !!agentId}
            disabled={!canManage || saving || !agentId}
            aria-label={t(($) => $.workspace.chat_room_duty_enable_label)}
            onCheckedChange={(checked) => setEnabled(!!checked && !!agentId)}
          />
        </SettingsRow>

        <SettingsRow
          label={t(($) => $.workspace.chat_room_duty_status_label)}
          description={
            status
              ? reason ||
                (status.available
                  ? t(($) => $.workspace.chat_room_duty_status_available)
                  : "")
              : t(($) => $.workspace.chat_room_duty_status_disabled)
          }
        >
          <div className="flex flex-wrap items-center justify-end gap-2">
            {status?.is_duty_agent ? (
              <Badge variant="outline">
                {t(($) => $.workspace.chat_room_duty_agent_label)}
              </Badge>
            ) : null}
            {status?.runtime_id ? (
              <Badge variant="secondary">
                {status.runtime_name || status.runtime_id}
              </Badge>
            ) : null}
            {status?.available ? (
              <Badge>{t(($) => $.workspace.chat_room_duty_status_available)}</Badge>
            ) : (
              <Badge variant="secondary">
                {t(($) => $.workspace.chat_room_duty_status_unavailable)}
              </Badge>
            )}
            {status?.runtime_busy ? (
              <Badge variant="destructive">
                {t(($) => $.workspace.chat_room_duty_status_busy)}
              </Badge>
            ) : null}
            {canManage ? (
              <Button
                variant="outline"
                size="sm"
                disabled={!dirty || saving}
                onClick={() => void save()}
              >
                {t(($) => $.workspace.chat_room_duty_save)}
              </Button>
            ) : null}
          </div>
        </SettingsRow>
      </SettingsCard>
    </SettingsSection>
  );
}
