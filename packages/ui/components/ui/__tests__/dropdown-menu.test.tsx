import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it } from "vitest";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from "../dropdown-menu";

afterEach(cleanup);

function MenuWithSubmenu() {
  return (
    <>
      <DropdownMenuItem>Rename</DropdownMenuItem>
      <DropdownMenuSub>
        <DropdownMenuSubTrigger>Move</DropdownMenuSubTrigger>
        <DropdownMenuSubContent>
          <DropdownMenuItem>Alpha</DropdownMenuItem>
        </DropdownMenuSubContent>
      </DropdownMenuSub>
    </>
  );
}

describe("DropdownMenu", () => {
  it("keeps a triggerless controlled menu open when its submenu opens", async () => {
    const user = userEvent.setup();
    render(
      <DropdownMenu open onOpenChange={() => {}}>
        <DropdownMenuContent>
          <MenuWithSubmenu />
        </DropdownMenuContent>
      </DropdownMenu>,
    );

    expect(document.querySelectorAll('[data-slot="dropdown-menu-anchor"]')).toHaveLength(1);
    await user.hover(screen.getByRole("menuitem", { name: "Move" }));
    expect(await screen.findByRole("menuitem", { name: "Alpha" })).toBeInTheDocument();
    expect(screen.getAllByRole("menu")).toHaveLength(2);
    expect(screen.getByRole("menuitem", { name: "Rename" })).toBeInTheDocument();
  });

  it("does not add an anchor trigger when a real trigger is present", () => {
    render(
      <DropdownMenu>
        <DropdownMenuTrigger>Open</DropdownMenuTrigger>
        <DropdownMenuContent>
          <MenuWithSubmenu />
        </DropdownMenuContent>
      </DropdownMenu>,
    );

    const trigger = screen.getByRole("button", { name: "Open" });
    expect(document.querySelector('[data-slot="dropdown-menu-anchor"]')).toBeNull();
    fireEvent.click(trigger);
    expect(screen.getByRole("menu")).toBeInTheDocument();
  });
});
