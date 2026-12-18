import { afterEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { EditorContent, useEditor, type Editor } from "@tiptap/react";
import { I18nProvider } from "@multica/core/i18n/react";
import enCommon from "../../locales/en/common.json";
import enEditor from "../../locales/en/editor.json";
import enIssues from "../../locales/en/issues.json";
import type { MentionItem } from "./mention-suggestion";
import { createEditorExtensions } from "./index";

vi.mock("@multica/core/platform", () => ({
  getCurrentWsId: () => "ws-1",
}));

vi.mock("@multica/core/search-index", () => ({
  searchIssues: vi.fn().mockResolvedValue({ issues: [], total: 0 }),
  searchProjects: vi.fn().mockResolvedValue({ projects: [], total: 0 }),
}));

vi.mock("@multica/core/issue-statuses/hooks", () => ({
  useIssueStatuses: () => ({
    colorOf: () => null,
    iconOf: () => null,
  }),
}));

vi.mock("../../common/actor-avatar", () => ({
  ActorAvatar: ({ actorId }: { actorId: string }) => (
    <span data-testid={`avatar-${actorId}`} />
  ),
}));

const ROOM_ITEMS: MentionItem[] = [
  { id: "all", label: "Everyone", type: "all" },
  { id: "agent-lead", label: "蓝染-指挥", type: "agent", badge: "队长" },
  { id: "agent-2", label: "葛力姆乔-研发", type: "agent", badge: "成员" },
];

function typeIntoEditor(ed: Editor, text: string) {
  for (const ch of text) {
    const { from, to } = ed.state.selection;
    let handled = false;
    ed.view.someProp("handleTextInput", (fn) => {
      if (fn(ed.view, from, to, ch, () => ed.state.tr.insertText(ch, from, to))) {
        handled = true;
        return true;
      }
      return false;
    });
    if (!handled) ed.view.dispatch(ed.state.tr.insertText(ch, from, to));
  }
}

function TestRoomMentionEditor({
  qc,
  onReady,
}: {
  qc: QueryClient;
  onReady: (editor: Editor) => void;
}) {
  const editor = useEditor({
    extensions: createEditorExtensions({
      placeholder: "在群里说点什么…",
      queryClient: qc,
      mentionMode: "room",
      getMentionRoomItems: () => ROOM_ITEMS,
      getMentionRoomListLabels: () => ({
        ariaLabel: "@成员选择器",
        emptyLabel: "没有匹配的成员",
      }),
      submitOnPlainEnter: true,
      enableSlashCommands: false,
      onUploadFileRef: { current: undefined },
    }),
    onCreate: ({ editor: created }) => onReady(created),
  });
  return <EditorContent editor={editor} />;
}

afterEach(() => {
  document.body.innerHTML = "";
});

describe("group room @ mention in ContentEditor", () => {
  async function mountEditor() {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    let captured: Editor | null = null;
    render(
      <QueryClientProvider client={qc}>
        <I18nProvider
          locale="en"
          resources={{ en: { common: enCommon, editor: enEditor, issues: enIssues } }}
        >
          <TestRoomMentionEditor
            qc={qc}
            onReady={(ed) => {
              captured = ed;
            }}
          />
        </I18nProvider>
      </QueryClientProvider>,
    );
    await vi.waitFor(() => expect(captured).not.toBeNull());
    return captured!;
  }

  it("renders the selected room member as an @name mention node, not raw mention markdown", async () => {
    const ed = await mountEditor();
    ed.commands.focus("end");
    typeIntoEditor(ed, "请 @");

    await vi.waitFor(() => {
      const list = document.querySelector('[role="listbox"][aria-label="@成员选择器"]');
      expect(list).not.toBeNull();
      expect(list?.textContent).toContain("蓝染-指挥");
      expect(list?.textContent).toContain("葛力姆乔-研发");
    });

    const option = Array.from(
      document.querySelectorAll('[role="listbox"] [role="option"]'),
    ).find((el) => el.textContent?.includes("葛力姆乔-研发")) as HTMLButtonElement;
    expect(option).toBeDefined();
    fireEvent.click(option);

    const dom = ed.view.dom;
    await vi.waitFor(() => {
      expect(dom.querySelector(".mention")?.textContent).toBe("@葛力姆乔-研发");
    });
    expect(dom.textContent).toContain("请 @葛力姆乔-研发");
    // The visible editor never exposes the canonical Markdown link text.
    expect(dom.textContent).not.toContain("mention://");
    expect(dom.textContent).not.toContain("[@葛力姆乔-研发]");
    expect(dom.innerHTML).not.toContain("mention://");

    // Serialization stays in the canonical format the room backend routes on.
    expect(ed.getMarkdown().trim()).toBe(
      "请 [@葛力姆乔-研发](mention://agent/agent-2)",
    );
  });

  it("renders the Everyone special item and serializes it as an all mention", async () => {
    const ed = await mountEditor();
    ed.commands.focus("end");
    typeIntoEditor(ed, "@");

    await vi.waitFor(() => {
      const list = document.querySelector('[role="listbox"][aria-label="@成员选择器"]');
      expect(list?.textContent).toContain("Everyone");
    });

    const option = Array.from(
      document.querySelectorAll('[role="listbox"] [role="option"]'),
    ).find((el) => el.textContent?.includes("Everyone")) as HTMLButtonElement;
    expect(option).toBeDefined();
    fireEvent.click(option);

    await vi.waitFor(() => {
      expect(ed.view.dom.querySelector(".mention")?.textContent).toBe("@Everyone");
    });
    expect(ed.getMarkdown().trim()).toBe("[@Everyone](mention://all/all)");
  });

  it("filters the room roster and inserts leader via keyboard selection", async () => {
    const ed = await mountEditor();
    ed.commands.focus("end");
    typeIntoEditor(ed, "@蓝染");

    await vi.waitFor(() => {
      const options = document.querySelectorAll(
        '[role="listbox"][aria-label="@成员选择器"] [role="option"]',
      );
      expect(options).toHaveLength(1);
      expect(options[0]?.textContent).toContain("蓝染-指挥");
    });

    fireEvent.keyDown(ed.view.dom, { key: "Enter" });
    await vi.waitFor(() => {
      expect(ed.view.dom.querySelector(".mention")?.textContent).toBe("@蓝染-指挥");
    });
    expect(ed.view.dom.textContent).not.toContain("mention://");
    expect(ed.getMarkdown().trim()).toBe(
      "[@蓝染-指挥](mention://agent/agent-lead)",
    );
  });
});
