import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { I18nProvider } from "@multica/core/i18n/react";
import enCommon from "../../locales/en/common.json";
import enSettings from "../../locales/en/settings.json";

const state = vi.hoisted(() => ({
  status: {
    agent_id: "agent-1",
    agent_name: "Duty Agent",
    enabled: false,
    runtime_id: "runtime-1",
    runtime_name: "Duty Runtime",
    runtime_status: "online",
    runtime_online: true,
    runtime_busy: false,
    agent_active_tasks: 0,
    runtime_active_tasks: 0,
    supports_duty: true,
    available: true,
    fallback_reason: "",
  } as Record<string, unknown>,
  update: vi.fn(),
  setQueryData: vi.fn(),
  invalidateQueries: vi.fn(),
}));

vi.mock("@tanstack/react-query", () => ({
  useQuery: (options?: { queryKey?: unknown[] }) => {
    if (options?.queryKey?.[0] === "agents") {
      return {
        data: [{ id: "agent-1", name: "Duty Agent", archived_at: null }],
        isFetched: true,
      };
    }
    if (options?.queryKey?.[0] === "chat-room-duty-agent") {
      return { data: state.status, isFetched: true };
    }
    return { data: [], isFetched: true };
  },
  useQueryClient: () => ({
    setQueryData: state.setQueryData,
    invalidateQueries: state.invalidateQueries,
    getQueryData: vi.fn(),
  }),
}));

vi.mock("@multica/core/api", () => ({
  api: {
    getChatRoomDutyAgent: vi.fn(),
    updateChatRoomDutyAgent: (...args: unknown[]) => state.update(...args),
  },
}));

vi.mock("@multica/core/paths", () => ({
  useCurrentWorkspace: () => ({ id: "workspace-1", settings: { github_enabled: true } }),
}));

vi.mock("@multica/core/workspace/queries", () => ({
  agentListOptions: (wsId: string) => ({ queryKey: ["agents", wsId], queryFn: vi.fn() }),
  workspaceKeys: { list: () => ["workspaces", "list"] },
}));

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { ChatRoomDutyAgentSection } from "./chat-room-duty-agent-section";

const TEST_RESOURCES = { en: { common: enCommon, settings: enSettings } };
function Wrapper({ children }: { children: ReactNode }) {
  return (
    <I18nProvider locale="en" resources={TEST_RESOURCES}>
      {children}
    </I18nProvider>
  );
}

describe("ChatRoomDutyAgentSection", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    state.status = {
      ...state.status,
      agent_id: "agent-1",
      enabled: false,
      available: true,
      fallback_reason: "",
    };
  });
  afterEach(() => cleanup());

  it("syncs workspace settings cache after saving so later setting saves cannot overwrite duty config", async () => {
    state.update.mockResolvedValue({
      ...state.status,
      enabled: true,
      agent_id: "agent-1",
    });
    const user = userEvent.setup();
    render(<ChatRoomDutyAgentSection canManage />, { wrapper: Wrapper });

    await user.click(await screen.findByRole("switch", { name: "Enable duty agent" }));
    await user.click(screen.getByRole("button", { name: "Save duty agent" }));

    await waitFor(() =>
      expect(state.update).toHaveBeenCalledWith("workspace-1", {
        agent_id: "agent-1",
        enabled: true,
      }),
    );

    const workspaceCall = state.setQueryData.mock.calls.find(
      ([key]) => Array.isArray(key) && key[0] === "workspaces",
    );
    expect(workspaceCall).toBeTruthy();
    const updater = workspaceCall![1] as (old: unknown[]) => unknown[];
    const next = updater([
      { id: "workspace-1", settings: { github_enabled: true, other: "keep" } },
      { id: "workspace-2", settings: { untouched: true } },
    ]) as { id: string; settings: Record<string, unknown> }[];
    expect(next[0]!.settings).toEqual({
      github_enabled: true,
      other: "keep",
      chat_room_duty_agent_id: "agent-1",
      chat_room_duty_agent_enabled: true,
    });
    expect(next[1]!.settings).toEqual({ untouched: true });
    expect(state.invalidateQueries).toHaveBeenCalledWith({
      queryKey: ["workspaces", "list"],
    });
  });
});
