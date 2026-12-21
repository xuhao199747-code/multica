// @vitest-environment jsdom
import { render, waitFor } from "@testing-library/react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { BootPlaceholder } from "./boot-loading";

describe("BootPlaceholder", () => {
  it("renders the static loading markup on the server", () => {
    const html = renderToStaticMarkup(<BootPlaceholder />);
    expect(html).toContain('id="multica-boot-placeholder"');
    expect(html).toContain("正在加载 Multica");
  });

  it("renders nothing after React mounts", async () => {
    const { container } = render(<BootPlaceholder />);
    await waitFor(() => {
      expect(container.querySelector("#multica-boot-placeholder")).toBeNull();
    });
    expect(container.innerHTML).toBe("");
  });
});
