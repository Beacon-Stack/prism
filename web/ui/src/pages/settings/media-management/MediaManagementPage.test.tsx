import { describe, expect, it } from "vitest";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { createElement } from "react";
import { server } from "@/test/handlers";
import { renderWithProviders } from "@/test/helpers";
import { ConfirmProvider } from "@beacon-shared/ConfirmDialog";
import type { MediaManagement } from "@/types";
import MediaManagementPage from "./MediaManagementPage";

const settings: MediaManagement = {
  rename_movies: true,
  standard_movie_format: "{Movie Title} ({Release Year})",
  movie_folder_format: "{Movie Title} ({Release Year})",
  colon_replacement: "space-dash",
  import_extra_files: false,
  extra_file_extensions: "srt",
  unmonitor_deleted_movies: false,
  recycle_bin_path: "",
  recycle_bin_cleanup_days: 7,
};

function serve(overrides: Partial<MediaManagement> = {}) {
  const calls: { method: string; url: string; body?: unknown }[] = [];
  server.use(
    http.get("/api/v1/media-management", () =>
      HttpResponse.json({ ...settings, ...overrides }),
    ),
    http.put("/api/v1/media-management", async ({ request }) => {
      const body = await request.json();
      calls.push({ method: "PUT", url: request.url, body });
      return HttpResponse.json(body as MediaManagement);
    }),
    http.post("/api/v1/recycle-bin/empty", ({ request }) => {
      calls.push({ method: "POST", url: request.url });
      return HttpResponse.json({ deleted: 2 });
    }),
  );
  return calls;
}

function renderPage() {
  return renderWithProviders(
    createElement(ConfirmProvider, null, createElement(MediaManagementPage)),
  );
}

describe("MediaManagementPage recycle bin", () => {
  it("saves the recycle bin folder and cleanup period", async () => {
    const calls = serve();
    renderPage();
    const user = userEvent.setup();
    await user.type(await screen.findByLabelText("Recycle Bin"), "/data/recycle");
    const days = screen.getByLabelText("Recycle Bin Cleanup (days)");
    await user.clear(days);
    await user.type(days, "30");
    await user.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(calls).toHaveLength(1));
    const body = calls[0].body as MediaManagement;
    expect(body.recycle_bin_path).toBe("/data/recycle");
    expect(body.recycle_bin_cleanup_days).toBe(30);
  });

  it("empties the recycle bin only after confirming", async () => {
    const calls = serve({ recycle_bin_path: "/data/recycle" });
    renderPage();
    const user = userEvent.setup();
    await user.click(
      await screen.findByRole("button", { name: "Empty recycle bin" }),
    );
    expect(calls).toEqual([]);
    await user.click(await screen.findByRole("button", { name: "Empty" }));
    await waitFor(() =>
      expect(calls.map((c) => c.method)).toEqual(["POST"]),
    );
  });
});
