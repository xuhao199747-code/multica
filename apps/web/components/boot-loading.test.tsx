// @vitest-environment jsdom
import { act, render, waitFor } from "@testing-library/react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { AppReadyGate, BootPlaceholder } from "./boot-loading";

describe("BootPlaceholder", () => {
  it("renders the static loading markup on the server", () => {
    const html = renderToStaticMarkup(<BootPlaceholder />);
    expect(html).toContain('id="multica-boot-placeholder"');
    expect(html).toContain("正在加载 Multica");
  });

  it("stays mounted until the locale bundle renders the app", async () => {
    const { container } = render(<BootPlaceholder />);
    expect(container.querySelector("#multica-boot-placeholder")).not.toBeNull();
    act(() => {
      window.dispatchEvent(new Event("multica:app-ready"));
    });
    await waitFor(() => {
      expect(container.querySelector("#multica-boot-placeholder")).toBeNull();
    });
    expect(container.innerHTML).toBe("");
  });

  it("AppReadyGate signals the placeholder", async () => {
    render(
      <>
        <BootPlaceholder />
        <AppReadyGate locale="en">
          <span>ready</span>
        </AppReadyGate>
      </>,
    );
    await waitFor(() => {
      expect(document.getElementById("multica-boot-placeholder")).toBeNull();
    });
  });
});
