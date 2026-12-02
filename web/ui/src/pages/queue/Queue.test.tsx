import { describe, it, expect } from "vitest";
import { screen, waitFor } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { server } from "@/test/handlers";
import { queueItemFixture } from "@/test/fixtures";
import { renderWithProviders } from "@/test/helpers";
import { createElement } from "react";
import Queue from "./Queue";

function renderPage() {
  return renderWithProviders(createElement(Queue));
}

describe("Queue", () => {
  it("renders heading", () => {
    renderPage();
    expect(screen.getByText("Queue")).toBeInTheDocument();
  });

  it("shows loading skeletons", () => {
    server.use(http.get("/api/v1/queue", () => new Promise(() => {})));
    const { container } = renderPage();
    expect(container.querySelectorAll(".skeleton").length).toBeGreaterThan(0);
  });

  it("shows empty state when queue is empty", async () => {
    server.use(http.get("/api/v1/queue", () => HttpResponse.json([])));
    renderPage();
    await waitFor(() =>
      expect(screen.getByText("Queue is empty")).toBeInTheDocument()
    );
    expect(screen.getByText("No downloads in progress.")).toBeInTheDocument();
  });

  it("renders queue items with release titles", async () => {
    server.use(
      http.get("/api/v1/queue", () =>
        HttpResponse.json([queueItemFixture])
      )
    );
    renderPage();
    await waitFor(() =>
      expect(screen.getByText(/Fight\.Club/)).toBeInTheDocument()
    );
    expect(screen.getByText("1 item — 1 active")).toBeInTheDocument();
  });

  it("shows Downloading indicator for active items", async () => {
    server.use(
      http.get("/api/v1/queue", () =>
        HttpResponse.json([queueItemFixture])
      )
    );
    renderPage();
    // "Downloading" appears as both the status badge and the indicator label
    await waitFor(() =>
      expect(screen.getAllByText("Downloading").length).toBeGreaterThanOrEqual(1)
    );
  });

  it("shows speed and connected seeders for a measured download", async () => {
    server.use(
      http.get("/api/v1/queue", () =>
        HttpResponse.json([
          {
            ...queueItemFixture,
            status: "downloading",
            health: {
              slow: false,
              download_rate: 5 * 1024 * 1024,
              eta_seconds: 3 * 3600,
              tracker_known: true,
              tracker_seeders: 40,
              connected_seeds: 25,
              checked_at: "2026-12-02T12:00:00Z",
            },
          },
        ]),
      ),
    );
    renderPage();
    expect(await screen.findByText(/about 3 hours left · connected to 25 of 40 seeders/)).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("warns about a slow download and offers to find a faster release", async () => {
    server.use(
      http.get("/api/v1/queue", () =>
        HttpResponse.json([
          {
            ...queueItemFixture,
            status: "downloading",
            health: {
              slow: true,
              reason: "About 21 hours left at this speed: connected to 3 of the 32 seeders trackers report.",
              download_rate: 600000,
              eta_seconds: 21 * 3600,
              tracker_known: true,
              tracker_seeders: 32,
              connected_seeds: 3,
              checked_at: "2026-12-02T12:00:00Z",
            },
          },
        ]),
      ),
    );
    renderPage();
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Slow download. About 21 hours left at this speed: connected to 3 of the 32 seeders trackers report.");
    expect(screen.getByRole("button", { name: "Find a faster release" })).toBeInTheDocument();
  });
});
