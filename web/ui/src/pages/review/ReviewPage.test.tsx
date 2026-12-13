import { describe, it, expect } from "vitest";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { createElement } from "react";
import { server } from "@/test/handlers";
import { renderWithProviders } from "@/test/helpers";
import { ConfirmProvider } from "@beacon-shared/ConfirmDialog";
import type { RemovalRequest, RemovedFile } from "@/api/removal-requests";
import ReviewIcon from "@/components/ReviewIcon";
import ReviewPage, { reasonText } from "./ReviewPage";

const request: RemovalRequest = {
  id: "r1",
  path: "/data/movies/Heat.1995.720p/Heat.1995.720p.mkv",
  size_bytes: 1_500_000_000,
  reason: "duplicate_title",
  keep_path: "/data/movies/Heat (1995)/Heat (1995).mkv",
  also_paths: [],
  requested_by: "atlas",
  status: "pending",
  created_at: "2026-01-01T00:00:00Z",
  movie_file_id: "mf1",
  movie_id: "m1",
  movie_title: "Heat",
  only_file: false,
};

const removedFile: RemovedFile = {
  id: "rf1",
  path: "/data/movies/Heat.1995.720p/Heat.1995.720p.mkv",
  also_paths: [],
  size_bytes: 1_500_000_000,
  movie_id: "m1",
  movie_title: "Heat",
  quality: { name: "Bluray-720p" },
  bin_path: "/data/recycle/Heat.1995.720p/Heat.1995.720p.mkv",
  removed_at: "2026-01-02T00:00:00Z",
  requested_by: "atlas",
  reason: "duplicate_title",
  state: "in_bin",
  release: { link: "recorded", title: "Heat.1995.720p.BluRay.x264-GRP" },
};

function serveRemoved(items: RemovedFile[]) {
  const calls: string[] = [];
  server.use(
    http.get("/api/v1/removed-files", () => HttpResponse.json({ items })),
    http.post("/api/v1/removed-files/:id/:action", ({ params }) => {
      calls.push(`${String(params.action)} ${String(params.id)}`);
      if (params.action === "grab") {
        return HttpResponse.json({
          result: "grabbed",
          same_release: true,
          release_title: "Heat.1995.720p.BluRay.x264-GRP",
        });
      }
      return HttpResponse.json({ ...items[0], state: "restoring" }, { status: 202 });
    }),
  );
  return calls;
}

function serve(items: RemovalRequest[]) {
  const calls: string[] = [];
  server.use(
    http.get("/api/v1/removal-requests", () =>
      HttpResponse.json({ items, pending: items.length }),
    ),
    http.post("/api/v1/removal-requests/:id/:action", ({ params }) => {
      calls.push(`${String(params.action)} ${String(params.id)}`);
      return HttpResponse.json({ ...items[0], status: "removed" });
    }),
  );
  return calls;
}

function renderPage() {
  return renderWithProviders(
    createElement(ConfirmProvider, null, createElement(ReviewPage)),
  );
}

describe("ReviewPage", () => {
  it("shows a marked file with why it was marked and the copy that is kept", async () => {
    serve([request]);
    renderPage();
    expect(await screen.findByText("Heat.1995.720p.mkv")).toBeInTheDocument();
    expect(
      screen.getByText("Atlas found another copy of the same title."),
    ).toBeInTheDocument();
    expect(
      screen.getByText("/data/movies/Heat (1995)/Heat (1995).mkv"),
    ).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Heat" })).toBeInTheDocument();
    expect(screen.getByText("Waiting (1)")).toBeInTheDocument();
  });

  it("removes a file only after a confirmation", async () => {
    const calls = serve([request]);
    renderPage();
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: "Remove file" }));
    // The dialog asks first; nothing has been sent yet.
    expect(calls).toEqual([]);
    const confirmButtons = await screen.findAllByRole("button", {
      name: "Remove file",
    });
    await user.click(confirmButtons[confirmButtons.length - 1]);
    await waitFor(() => expect(calls).toEqual(["remove r1"]));
  });

  it("keeps a file without asking twice", async () => {
    const calls = serve([request]);
    renderPage();
    await userEvent.click(
      await screen.findByRole("button", { name: "Keep file" }),
    );
    await waitFor(() => expect(calls).toEqual(["dismiss r1"]));
  });

  it("warns before a movie loses its only file, and says why a removal was refused", async () => {
    serve([
      {
        ...request,
        movie_id: "m1",
        movie_title: "Heat",
        only_file: true,
        last_error: "the file has changed since it was marked",
      },
    ]);
    renderPage();
    expect(
      await screen.findByText(/This is the only file of Heat/),
    ).toHaveTextContent("Prism will not fetch it again until you ask");
    expect(screen.queryByText(/Its status stays as it is\.$/)).toBeNull();
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Not removed: the file has changed since it was marked",
    );
  });

  it("lists the other names removed with a file, and warns of a name outside the library", async () => {
    serve([
      {
        ...request,
        also_paths: ["/data/movies/Heat dup/Heat.mkv"],
        link_count: 3,
        names_elsewhere: 1,
      },
    ]);
    renderPage();
    expect(
      await screen.findByText("/data/movies/Heat dup/Heat.mkv"),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        "This file has another name outside the library, usually the download still being seeded. Removing it here frees no space until that one is gone too.",
      ),
    ).toBeInTheDocument();
    expect(
      screen.getByText("Space is freed only when the recycle bin is emptied."),
    ).toBeInTheDocument();
  });

  it("does not warn when every other name is removed with the file", async () => {
    serve([{ ...request, also_paths: ["/data/movies/b.mkv"], link_count: 2 }]);
    renderPage();
    expect(await screen.findByText("/data/movies/b.mkv")).toBeInTheDocument();
    expect(screen.queryByText(/another name outside the library/)).toBeNull();
  });

  it("shows a file being checked, with nothing to press", async () => {
    serve([{ ...request, status: "checking" }]);
    renderPage();
    expect(
      await screen.findByText(/Checking the file and moving it to the recycle bin/),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Remove file" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Keep file" })).toBeDisabled();
  });

  it("lists removed files, and puts one back or downloads it again", async () => {
    serve([]);
    const calls = serveRemoved([removedFile]);
    renderPage();
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: "Removed" }));
    expect(
      await screen.findByText("Downloaded as Heat.1995.720p.BluRay.x264-GRP"),
    ).toBeInTheDocument();
    expect(
      screen.getByText("/data/recycle/Heat.1995.720p/Heat.1995.720p.mkv"),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Restore" }));
    await user.click(screen.getByRole("button", { name: "Grab again" }));
    await waitFor(() => expect(calls).toEqual(["restore rf1", "grab rf1"]));
  });

  it("offers only a new download once a file has left the recycle bin", async () => {
    serve([]);
    serveRemoved([
      {
        ...removedFile,
        state: "gone",
        release: { link: "guessed", title: "Heat.1995.720p.BluRay.x264-GRP" },
      },
    ]);
    renderPage();
    await userEvent.click(await screen.findByRole("button", { name: "Removed" }));
    expect(
      await screen.findByText(/Probably downloaded as/),
    ).toBeInTheDocument();
    expect(screen.getByText(/No longer in the recycle bin/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Restore" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Grab again" })).toBeInTheDocument();
  });

  it("says so when nothing waits", async () => {
    serve([]);
    renderPage();
    expect(await screen.findByText(/Nothing is waiting/)).toBeInTheDocument();
  });
});

describe("reasonText", () => {
  it("names the app and what it found", () => {
    expect(reasonText({ ...request, reason: "duplicate_identical" })).toMatch(
      /^Atlas found an identical copy/,
    );
    expect(
      reasonText({ ...request, reason: "other", requested_by: undefined }),
    ).toBe("Another app marked this file for removal.");
  });
});

describe("ReviewIcon", () => {
  it("carries a dot only while something waits", async () => {
    serve([request]);
    const { unmount } = renderWithProviders(createElement(ReviewIcon));
    expect(await screen.findByTestId("review-waiting")).toBeInTheDocument();
    unmount();

    serve([]);
    renderWithProviders(createElement(ReviewIcon));
    await waitFor(() =>
      expect(screen.queryByTestId("review-waiting")).not.toBeInTheDocument(),
    );
  });
});
