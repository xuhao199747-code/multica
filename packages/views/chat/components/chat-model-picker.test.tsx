import { beforeEach, describe, expect, it, vi } from "vitest";
import type { ComponentProps } from "react";
import { fireEvent, render, screen } from "@testing-library/react";
import { I18nProvider } from "@multica/core/i18n/react";
import type { Agent, AgentRuntime, RuntimeModelsResult } from "@multica/core/types";
import enChat from "../../locales/en/chat.json";
import enCommon from "../../locales/en/common.json";

const queryState = vi.hoisted(() => ({
  data: undefined as RuntimeModelsResult | undefined,
  isLoading: false,
  isFetching: false,
  isError: false,
  isSuccess: false,
}));

vi.mock("@tanstack/react-query", () => ({
  useQuery: () => queryState,
  useQueryClient: () => ({ invalidateQueries: vi.fn(), fetchQuery: vi.fn() }),
}));
vi.mock("@multica/core/runtimes", () => ({
  runtimeModelsOptions: () => ({ queryKey: ["runtimes", "models", "rt-1"] }),
  refreshRuntimeModels: vi.fn(async () => undefined),
}));

import { ChatModelPicker } from "./chat-model-picker";

const TEST_RESOURCES = { en: { chat: enChat, common: enCommon } };

const agent = {
  id: "agent-1",
  runtime_id: "rt-1",
  model: "",
  thinking_level: "",
} as Agent;

const runtime = {
  id: "rt-1",
  provider: "claude",
  status: "online",
} as AgentRuntime;

const CATALOG: RuntimeModelsResult = {
  supported: true,
  models: [
    {
      id: "claude-sonnet-4-6",
      label: "Claude Sonnet 4.6",
      default: true,
      thinking: {
        supported_levels: [
          { value: "low", label: "Low" },
          { value: "medium", label: "Medium" },
          { value: "high", label: "High" },
          { value: "xhigh", label: "Extra high" },
        ],
        default_level: "medium",
      },
    },
    {
      id: "gpt-5",
      label: "GPT-5",
      thinking: {
        supported_levels: [{ value: "low", label: "Low" }],
      },
    },
  ],
  unavailableModels: [],
};

function renderPicker(
  props: Partial<ComponentProps<typeof ChatModelPicker>> = {},
) {
  const onChange = props.onChange ?? vi.fn();
  const view = render(
    <I18nProvider locale="en" resources={TEST_RESOURCES}>
      <ChatModelPicker
        agent={agent}
        runtime={runtime}
        sessionModel={null}
        sessionThinkingLevel={null}
        onChange={onChange}
        {...props}
      />
    </I18nProvider>,
  );
  return { onChange, ...view };
}

describe("ChatModelPicker", () => {
  beforeEach(() => {
    queryState.data = CATALOG;
    queryState.isLoading = false;
    queryState.isFetching = false;
    queryState.isError = false;
    queryState.isSuccess = true;
  });

  it("shows the effective model and inherits default effort when nothing is overridden", () => {
    renderPicker({ sessionThinkingLevel: "high" });
    expect(
      screen.getByRole("button", { name: "Model and reasoning effort: Claude Sonnet 4.6 · High" }),
    ).toHaveTextContent("Claude Sonnet 4.6");
  });

  it("renders a non-interactive capsule in read-only mode", () => {
    const { container } = renderPicker({
      readOnly: true,
      readOnlyHint: "Group chats use the leader's model",
      agent: {
        ...agent,
        model: "claude-sonnet-4-6",
        thinking_level: "high",
      } as Agent,
      onChange: undefined,
    });
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
    const capsule = container.querySelector('[data-slot="chat-model-picker"]');
    expect(capsule).toHaveAttribute("data-readonly", "true");
    expect(capsule).toHaveTextContent("Claude Sonnet 4.6");
    expect(capsule).toHaveTextContent("High");
    expect(capsule).toHaveAttribute("title", "Group chats use the leader's model");
  });

  it("renders the effort slider from the selected model's catalog and selects a level", () => {
    const { onChange } = renderPicker({ sessionThinkingLevel: "high" });
    fireEvent.click(
      screen.getByRole("button", { name: /Model and reasoning effort/ }),
    );
    expect(screen.getByRole("radiogroup", { name: "Reasoning effort" })).toBeInTheDocument();
    for (const label of ["Low", "Medium", "High", "Extra high"]) {
      expect(screen.getByRole("radio", { name: label })).toBeInTheDocument();
    }
    fireEvent.click(screen.getByRole("radio", { name: "Low" }));
    expect(onChange).toHaveBeenCalledWith({
      model: "claude-sonnet-4-6",
      thinking_level: "low",
    });
  });

  it("selects a level when the effort slider is dragged across stops", () => {
    const { onChange } = renderPicker({ sessionThinkingLevel: "low" });
    fireEvent.click(
      screen.getByRole("button", { name: /Model and reasoning effort/ }),
    );
    const group = screen.getByRole("radiogroup", { name: "Reasoning effort" });
    group.getBoundingClientRect = () =>
      ({
        left: 0,
        top: 0,
        right: 100,
        bottom: 24,
        width: 100,
        height: 24,
        x: 0,
        y: 0,
        toJSON: () => ({}),
      }) as DOMRect;
    fireEvent.pointerDown(group, {
      pointerId: 1,
      pointerType: "mouse",
      button: 0,
      clientX: 5,
    });
    fireEvent.pointerMove(group, { pointerId: 1, clientX: 88 });
    fireEvent.pointerUp(group, { pointerId: 1, clientX: 88 });
    expect(onChange).toHaveBeenCalledWith({
      model: "claude-sonnet-4-6",
      thinking_level: "xhigh",
    });
  });

  it("uses an explicit empty thinking_level for the default (infinity) stop", () => {
    const { onChange } = renderPicker({ sessionThinkingLevel: "high" });
    fireEvent.click(
      screen.getByRole("button", { name: /Model and reasoning effort/ }),
    );
    fireEvent.click(
      screen.getByRole("radio", { name: "Default (no reasoning effort override)" }),
    );
    expect(onChange).toHaveBeenCalledWith({ thinking_level: "" });
  });

  it("clears an unsupported effort when switching models and pins the resolved model when picking effort without one", () => {
    const { onChange } = renderPicker({ sessionThinkingLevel: "high" });
    fireEvent.click(screen.getByRole("button", { name: /Model and reasoning effort/ }));
    fireEvent.click(screen.getByRole("button", { name: "Model" }));
    fireEvent.click(screen.getByRole("button", { name: /GPT-5/ }));
    expect(onChange).toHaveBeenCalledWith({ model: "gpt-5", thinking_level: "" });
  });

  it("pins the default model id when selecting an effort for an inherited empty model", () => {
    const { onChange } = renderPicker();
    fireEvent.click(screen.getByRole("button", { name: /Model:/ }));
    fireEvent.click(screen.getByRole("radio", { name: "High" }));
    expect(onChange).toHaveBeenCalledWith({
      model: "claude-sonnet-4-6",
      thinking_level: "high",
    });
  });

  it("supports manual model entry from the search field", () => {
    const { onChange } = renderPicker();
    fireEvent.click(screen.getByRole("button", { name: /Model:/ }));
    fireEvent.click(screen.getByRole("button", { name: "Model" }));
    fireEvent.change(screen.getByRole("textbox"), {
      target: { value: "my-custom-model" },
    });
    fireEvent.click(screen.getByRole("button", { name: 'Use "my-custom-model"' }));
    expect(onChange).toHaveBeenCalledWith({ model: "my-custom-model" });
  });
});
