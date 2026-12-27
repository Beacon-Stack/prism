import { beforeEach, describe, it, expect, vi } from "vitest";
import { screen, fireEvent, within } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { server } from "@/test/handlers";
import { renderWithProviders } from "@/test/helpers";
import { movieFixture, releaseFixture } from "@/test/fixtures";
import { ConfirmProvider } from "@beacon-shared/ConfirmDialog";
import type { Release } from "@/types";
import { ManualSearchModal } from "./ManualSearchModal";

// The search streams its results; ManualSearchModal.stream.test.tsx covers
// what the window shows while indexers are still answering. These tests cover
// the window once a search has finished.

function open(onClose = vi.fn()) {
  return renderWithProviders(
    <ConfirmProvider>
      <ManualSearchModal movieId="movie-1" movieTitle="Fight Club" onClose={onClose} />
    </ConfirmProvider>,
  );
}

// found answers the search with these releases, from one indexer, finished.
function found(releases: Release[]) {
  server.use(
    http.get("/api/v1/movies/movie-1/releases/stream", () =>
      HttpResponse.text(
        JSON.stringify({
          releases,
          indexers: [{ indexer_id: "a", indexer_name: "A", results: releases.length }],
          done: true,
        }) + "\n",
        { headers: { "Content-Type": "application/x-ndjson" } },
      ),
    ),
  );
}

const grabButton = () => screen.findByTitle("Grab this release");

describe("ManualSearchModal", () => {
  // The window also looks up the movie and its files for the header note.
  beforeEach(() => {
    server.use(
      http.get("/api/v1/movies/movie-1", () => HttpResponse.json(movieFixture)),
      http.get("/api/v1/movies/movie-1/files", () => HttpResponse.json([])),
    );
  });

  it("says it is searching until the first answer arrives", async () => {
    let answer!: () => void;
    const gate = new Promise<void>((r) => (answer = r));
    server.use(
      http.get("/api/v1/movies/movie-1/releases/stream", async () => {
        await gate;
        return HttpResponse.text(JSON.stringify({ releases: [], indexers: [], done: true }) + "\n");
      }),
    );
    open();
    expect(screen.getByText("Searching indexers...")).toBeInTheDocument();
    answer();
    expect(await screen.findByText("No releases found.")).toBeInTheDocument();
    expect(screen.queryByText("Searching indexers...")).not.toBeInTheDocument();
  });

  it("shows the movie's title in the header", () => {
    found([]);
    open();
    expect(screen.getByRole("heading", { name: "Fight Club" })).toBeInTheDocument();
  });

  it("offers to search again when nothing was found", async () => {
    found([]);
    open();
    expect(await screen.findByText("No releases found.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Search Again" })).toBeInTheDocument();
  });

  it("shows why a search failed, and searches again on Retry", async () => {
    server.use(
      http.get("/api/v1/movies/movie-1/releases/stream", () =>
        HttpResponse.json({ title: "No indexers configured" }, { status: 500 }),
      ),
    );
    open();
    expect(await screen.findByText("No indexers configured")).toBeInTheDocument();

    found([releaseFixture]);
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await grabButton()).toBeInTheDocument();
    expect(screen.queryByText("No indexers configured")).not.toBeInTheDocument();
  });

  it("lists each release with a way to grab it, and counts those with seeders", async () => {
    found([
      releaseFixture,
      { ...releaseFixture, guid: "release-2", title: "Fight.Club.1999.2160p.WEBDL", seeds: 0, peers: 0 },
    ]);
    open();
    expect(await screen.findByText("2 results · 1 with seeders")).toBeInTheDocument();

    const rows = screen.getAllByRole("row").slice(1);
    expect(rows).toHaveLength(2);
    expect(rows[0]).toHaveTextContent(releaseFixture.title);
    expect(rows[0]).toHaveTextContent("Test Indexer");
    expect(within(rows[0]).getByTitle("Grab this release")).toBeInTheDocument();
    expect(rows[1]).toHaveTextContent("Fight.Club.1999.2160p.WEBDL");
    expect(rows[1]).toHaveTextContent("No seeders");
    expect(within(rows[1]).getByTitle("No seeders — grab anyway?")).toBeInTheDocument();
  });

  it("names the quality profile and the file the movie has now", async () => {
    found([]);
    server.use(
      http.get("/api/v1/quality-profiles", () => HttpResponse.json([{ id: "qp-1", name: "HD-1080p" }])),
      http.get("/api/v1/movies/movie-1/files", () =>
        HttpResponse.json([{ id: "f1", quality: { ...releaseFixture.quality, name: "WEBDL-720p" } }]),
      ),
    );
    open();
    expect(await screen.findByText("HD-1080p")).toBeInTheDocument();
    expect(await screen.findByText("WEBDL-720p")).toBeInTheDocument();
  });

  // Closing

  it("closes when the backdrop is clicked", () => {
    found([]);
    const onClose = vi.fn();
    const { container } = open(onClose);
    fireEvent.click(container.querySelector("[style*='position: fixed']")!);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("closes from the close button", () => {
    found([]);
    const onClose = vi.fn();
    open(onClose);
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("closes on Escape", () => {
    found([]);
    const onClose = vi.fn();
    open(onClose);
    fireEvent.keyDown(document, { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  // Grabbing

  it("grabs a release, marks it grabbed and stays open", async () => {
    found([releaseFixture]);
    let sent: Record<string, unknown> | undefined;
    server.use(
      http.post("/api/v1/movies/movie-1/releases/grab", async ({ request }) => {
        sent = (await request.json()) as Record<string, unknown>;
        return HttpResponse.json({ id: "grab-1", movie_id: "movie-1", grabbed_at: "2025-01-01T00:00:00Z" });
      }),
    );
    const onClose = vi.fn();
    open(onClose);
    fireEvent.click(await grabButton());

    expect(await screen.findByText("Grabbed ✓")).toBeInTheDocument();
    expect(sent).toMatchObject({ guid: releaseFixture.guid, title: releaseFixture.title });
    expect(screen.queryByTitle("Grab this release")).not.toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("shows why a grab failed and leaves the release grabbable", async () => {
    found([releaseFixture]);
    server.use(
      http.post("/api/v1/movies/movie-1/releases/grab", () =>
        HttpResponse.json({ title: "No download client" }, { status: 500 }),
      ),
    );
    open();
    fireEvent.click(await grabButton());

    expect(await screen.findByText("No download client")).toBeInTheDocument();
    expect(screen.getByTitle("Grab this release")).toBeEnabled();
    expect(screen.queryByText("Grabbed ✓")).not.toBeInTheDocument();
  });

  it("asks before grabbing a release that was grabbed before", async () => {
    found([{ ...releaseFixture, already_grabbed_at: new Date().toISOString(), already_grabbed_status: "failed" }]);
    let grabs = 0;
    server.use(
      http.post("/api/v1/movies/movie-1/releases/grab", () => {
        grabs++;
        return HttpResponse.json({ id: "grab-1", movie_id: "movie-1", grabbed_at: "2025-01-01T00:00:00Z" });
      }),
    );
    open();
    fireEvent.click(await grabButton());

    expect(await screen.findByText(/status: failed\)\. Grab it again\?/)).toBeInTheDocument();
    expect(grabs).toBe(0);
    fireEvent.click(screen.getByRole("button", { name: "Grab again" }));
    expect(await screen.findByText("Grabbed ✓")).toBeInTheDocument();
    expect(grabs).toBe(1);
  });

  // Sorting

  const sortable: Release[] = [
    { ...releaseFixture, guid: "r-mid", title: "Mid", quality_score: 500, size: 10_000_000_000, seeds: 50, age_days: 100 },
    { ...releaseFixture, guid: "r-low", title: "Low", quality_score: 200, size: 5_000_000_000, seeds: 100, age_days: 10 },
    { ...releaseFixture, guid: "r-high", title: "High", quality_score: 900, size: 1_000_000_000, seeds: 5, age_days: 500 },
  ];

  const order = () =>
    screen
      .getAllByRole("row")
      .slice(1)
      .map((row) => row.querySelector("td div")?.textContent);

  async function openSortable() {
    found(sortable);
    open();
    await screen.findByText("3 results · 3 with seeders");
  }

  const header = (name: RegExp) => screen.getByRole("columnheader", { name });

  it("lists releases in the order the search returned them", async () => {
    await openSortable();
    expect(order()).toEqual(["Mid", "Low", "High"]);
  });

  it("sorts by a column: most first, then least first, then the search's order", async () => {
    await openSortable();
    fireEvent.click(header(/Seeds/));
    expect(order()).toEqual(["Low", "Mid", "High"]);
    fireEvent.click(header(/Seeds/));
    expect(order()).toEqual(["High", "Mid", "Low"]);
    fireEvent.click(header(/Seeds/));
    expect(order()).toEqual(["Mid", "Low", "High"]);
  });

  it("sorts by size", async () => {
    await openSortable();
    fireEvent.click(header(/Size/));
    expect(order()).toEqual(["Mid", "Low", "High"]);
    fireEvent.click(header(/Size/));
    expect(order()).toEqual(["High", "Low", "Mid"]);
  });

  it("sorts by age", async () => {
    await openSortable();
    fireEvent.click(header(/Age/));
    expect(order()).toEqual(["High", "Mid", "Low"]);
  });

  it("sorts by quality, and puts the better-seeded of equal quality first", async () => {
    found([
      ...sortable,
      { ...releaseFixture, guid: "r-high-2", title: "HighSeeded", quality_score: 900, seeds: 80 },
    ]);
    open();
    await screen.findByText("4 results · 4 with seeders");
    fireEvent.click(header(/Quality/));
    expect(order()).toEqual(["HighSeeded", "High", "Mid", "Low"]);
  });

  // Conflict pills

  const withConflict = (severity: "warning" | "caution", summary: string): Release => ({
    ...releaseFixture,
    conflicts: [{ dimension: "codec", severity, current: "x265", candidate: "x264", summary }],
  });

  it("flags a release that conflicts with the current file, with an icon for a warning", async () => {
    found([withConflict("warning", "Codec downgrade")]);
    open();
    const pill = await screen.findByText("Codec downgrade");
    expect(pill).toHaveAttribute("title", "codec: x265 → x264");
    expect(pill.querySelector("svg")).not.toBeNull();
  });

  it("flags a caution without the warning icon", async () => {
    found([withConflict("caution", "HDR difference")]);
    open();
    const pill = await screen.findByText("HDR difference");
    expect(pill.querySelector("svg")).toBeNull();
  });

  it("shows no conflict pills for a release without conflicts", async () => {
    found([{ ...releaseFixture, conflicts: [] }]);
    open();
    await grabButton();
    expect(screen.queryByText(/downgrade|difference/)).not.toBeInTheDocument();
  });
});
