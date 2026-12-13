import { describe, it, expect } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import { http, HttpResponse } from "msw";
import { createElement } from "react";
import { server } from "@/test/handlers";
import { movieFixture } from "@/test/fixtures";
import MovieDetail from "./MovieDetail";

function renderAt(pathname: string) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  });
  return render(
    createElement(
      QueryClientProvider,
      { client: queryClient },
      createElement(
        MemoryRouter,
        { initialEntries: [pathname] },
        createElement(
          Routes,
          null,
          createElement(Route, {
            path: "/movies/:id",
            element: createElement(MovieDetail),
          })
        )
      )
    )
  );
}

describe("MovieDetail — You might also like", () => {
  it("links in-library recommendations to /movies/:movie_id and non-library ones to /discover/:tmdb_id", async () => {
    server.use(
      http.get("/api/v1/movies/movie-1", () => HttpResponse.json(movieFixture)),
      http.get("/api/v1/movies/movie-1/files", () => HttpResponse.json([])),
      http.get("/api/v1/movies/movie-1/credits", () =>
        HttpResponse.json({
          cast: [],
          crew: [],
          recommendations: [
            {
              tmdb_id: 680,
              title: "Pulp Fiction",
              year: 1994,
              poster_path: "/pulp.jpg",
              in_library: false,
            },
            {
              tmdb_id: 155,
              title: "The Dark Knight",
              year: 2008,
              poster_path: "/tdk.jpg",
              in_library: true,
              movie_id: "movie-42",
            },
          ],
        })
      ),
      http.get("/api/v1/mediainfo/status", () =>
        HttpResponse.json({ available: false })
      ),
      http.get("/api/v1/editions", () => HttpResponse.json([]))
    );

    renderAt("/movies/movie-1");

    await waitFor(() =>
      expect(screen.getByText("You might also like")).toBeInTheDocument()
    );

    const section = screen.getByTestId("similar-movies");
    const links = within(section).getAllByRole("link");

    const pulp = links.find((a) => a.textContent?.includes("Pulp Fiction"));
    const tdk = links.find((a) => a.textContent?.includes("The Dark Knight"));

    expect(pulp).toBeDefined();
    expect(tdk).toBeDefined();
    expect(pulp).toHaveAttribute("href", "/discover/680");
    expect(tdk).toHaveAttribute("href", "/movies/movie-42");
  });
});

describe("MovieDetail — a file that is gone", () => {
  const goneFile = {
    id: "file-1",
    movie_id: "movie-1",
    path: "/movies/Dune (2021)/Dune (2021).mkv",
    size_bytes: 78_000_000_000,
    quality: { resolution: "2160p", source: "bluray", codec: "x265", hdr: "", name: "Bluray-2160p" },
    imported_at: "2026-05-04T19:14:38Z",
    missing: true,
  };

  it("says the file is not found instead of On Disk, and removes the record without touching the disk", async () => {
    const deletes: string[] = [];
    let files: unknown[] = [goneFile];
    server.use(
      http.get("/api/v1/movies/movie-1", () => HttpResponse.json(movieFixture)),
      http.get("/api/v1/movies/movie-1/files", () => HttpResponse.json(files)),
      http.get("/api/v1/movies/movie-1/credits", () => HttpResponse.json({ cast: [], crew: [], recommendations: [] })),
      http.delete("/api/v1/movies/movie-1/files/file-1", ({ request }) => {
        deletes.push(new URL(request.url).search);
        files = [];
        return new HttpResponse(null, { status: 204 });
      }),
    );

    renderAt("/movies/movie-1");

    const card = await screen.findByTestId("file-status-card");
    await waitFor(() => expect(within(card).getByText("File not found")).toBeInTheDocument());
    expect(within(card).queryByText("On Disk")).not.toBeInTheDocument();
    expect(within(card).getByText("/movies/Dune (2021)/Dune (2021).mkv")).toBeInTheDocument();

    within(card).getByRole("button", { name: "Remove record" }).click();

    await waitFor(() => expect(deletes).toEqual(["?delete_from_disk=false"]));
    await waitFor(() => expect(screen.getByTestId("file-status-card")).toHaveTextContent(/Missing/));
  });
});

describe("MovieDetail — a held movie", () => {
  it("says its file was removed and Prism waits, and lets the person end the hold", async () => {
    let movie: Record<string, unknown> = { ...movieFixture, held_since: "2026-12-13T10:00:00Z" };
    const ended: string[] = [];
    server.use(
      http.get("/api/v1/movies/movie-1", () => HttpResponse.json(movie)),
      http.get("/api/v1/movies/movie-1/files", () => HttpResponse.json([])),
      http.get("/api/v1/movies/movie-1/credits", () => HttpResponse.json({ cast: [], crew: [], recommendations: [] })),
      http.delete("/api/v1/movies/movie-1/hold", () => {
        ended.push("movie-1");
        movie = { ...movieFixture };
        return HttpResponse.json(movie);
      }),
    );

    renderAt("/movies/movie-1");

    const notice = await screen.findByTestId("held-notice");
    expect(notice).toHaveTextContent(
      `Its file was removed on ${new Date("2026-12-13T10:00:00Z").toLocaleDateString()}. Prism will not fetch it again until you ask.`,
    );
    expect(screen.getByTestId("file-status-card")).not.toHaveTextContent("searching");

    screen.getByRole("button", { name: "Fetch it again" }).click();
    await waitFor(() => expect(ended).toEqual(["movie-1"]));
    await waitFor(() => expect(screen.queryByTestId("held-notice")).not.toBeInTheDocument());
  });
});
