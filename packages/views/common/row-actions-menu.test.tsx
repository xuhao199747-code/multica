import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import {
  DropdownMenuItem,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
} from "@multica/ui/components/ui/dropdown-menu";
import type { RowMenuState } from "./point-menu";
import { RowActionsMenu, RowActionsPointMenu } from "./row-actions-menu";

describe("RowActionsMenu", () => {
  it("names its trigger so a screen reader can announce the row's actions", () => {
    render(
      <RowActionsMenu
        label="Chat actions"
        groups={[[{ key: "archive", icon: null, label: "Archive", onSelect: vi.fn() }]]}
      />,
    );

    expect(screen.getByRole("button", { name: "Chat actions" })).toBeInTheDocument();
  });

  it("runs the action the user picks", async () => {
    const onSelect = vi.fn();
    render(
      <RowActionsMenu
        label="Chat actions"
        groups={[[{ key: "archive", icon: null, label: "Archive", onSelect }]]}
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: "Chat actions" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "Archive" }));

    expect(onSelect).toHaveBeenCalledTimes(1);
  });

  it("stays out of the row's own click handling", () => {
    // The trigger sits inside a row that selects on click. Opening the menu
    // must not also select the row.
    const onRowClick = vi.fn();
    render(
      <div onClick={onRowClick}>
        <RowActionsMenu
          label="Chat actions"
          groups={[[{ key: "archive", icon: null, label: "Archive", onSelect: vi.fn() }]]}
        />
      </div>,
    );

    fireEvent.click(screen.getByRole("button", { name: "Chat actions" }));

    expect(onRowClick).not.toHaveBeenCalled();
  });

  it("renders nothing when every group is empty", () => {
    // A running chat with no pending task has no action to offer; an empty
    // trigger would be a dead control.
    const { container } = render(<RowActionsMenu label="Chat actions" groups={[[], []]} />);

    expect(container).toBeEmptyDOMElement();
  });
});

it("does not open an empty cursor menu", () => {
  render(
    <RowActionsPointMenu
      menu={{ open: true, point: { x: 30, y: 40 } }}
      onOpenChange={vi.fn()}
      groups={[[], []]}
    />,
  );
  expect(screen.queryByRole("menu")).not.toBeInTheDocument();
});

function CursorMenuWithSubmenu({ onPick }: { onPick: (projectId: string) => void }) {
  const [menu, setMenu] = useState<RowMenuState>({
    open: true,
    point: { x: 30, y: 40 },
  });
  return (
    <RowActionsPointMenu
      menu={menu}
      onOpenChange={(open) => setMenu((current) => ({ ...current, open }))}
      groups={[[{ key: "rename", icon: null, label: "Rename", onSelect: vi.fn() }]]}
      trailing={
        <DropdownMenuSub>
          <DropdownMenuSubTrigger>Move to project</DropdownMenuSubTrigger>
          <DropdownMenuSubContent>
            <DropdownMenuItem onClick={() => onPick("project-alpha")}>
              Alpha
            </DropdownMenuItem>
          </DropdownMenuSubContent>
        </DropdownMenuSub>
      }
    />
  );
}

it("keeps a cursor menu open while its submenu opens and picks a submenu item", async () => {
  const user = userEvent.setup();
  const onPick = vi.fn();
  render(<CursorMenuWithSubmenu onPick={onPick} />);

  await user.hover(screen.getByRole("menuitem", { name: "Move to project" }));
  const alpha = await screen.findByRole("menuitem", { name: "Alpha" });
  expect(screen.getAllByRole("menu")).toHaveLength(2);
  expect(screen.getByRole("menuitem", { name: "Rename" })).toBeInTheDocument();

  // jsdom has no layout for safePolygon to track the pointer path into the
  // portaled submenu, so activate the item directly.
  fireEvent.click(alpha);
  expect(onPick).toHaveBeenCalledExactlyOnceWith("project-alpha");
  await waitFor(() =>
    expect(screen.queryByRole("menu")).not.toBeInTheDocument(),
  );
});
