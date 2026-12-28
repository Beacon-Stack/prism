import { describe, it, expect, afterEach } from "vitest";
import { cleanup, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { server } from "@/test/handlers";
import { movieFixture } from "@/test/fixtures";
import { renderWithProviders } from "@/test/helpers";
import { createElement } from "react";
import Dashboard from "./Dashboard";

function renderPage() {
  return renderWithProviders(createElement(Dashboard));
}

function moviesResponse(movies: typeof movieFixture[]) {
  return { movies, total: movies.length, page: 1, per_page: 2000 };
}

describe("Dashboard", () => {
  // The sort order is kept in the browser; don't let one test hand it to the next.
  afterEach(() => localStorage.clear());

  it("renders heading", async () => {
    renderPage();
    expect(screen.getByText("Library")).toBeInTheDocument();
  });

  it("shows loading skeletons", () => {
    server.use(
      http.get("/api/v1/movies", () => new Promise(() => {}))
    );

    const { container } = renderPage();
    const skeletons = container.querySelectorAll(".skeleton");
    expect(skeletons.length).toBeGreaterThan(0);
  });

  it("shows empty state when no movies", async () => {
    server.use(
      http.get("/api/v1/movies", () =>
        HttpResponse.json(moviesResponse([]))
      )
    );

    renderPage();
    await waitFor(() =>
      expect(screen.getByText("No movies in your library")).toBeInTheDocument()
    );
    expect(
      screen.getByText("Search TMDB to add your first movie.")
    ).toBeInTheDocument();
  });

  it("shows error state on fetch failure", async () => {
    server.use(
      http.get("/api/v1/movies", () =>
        HttpResponse.json({ error: "fail" }, { status: 500 })
      )
    );

    renderPage();
    await waitFor(() =>
      expect(screen.getByText("Failed to load movies.")).toBeInTheDocument()
    );
  });

  it("renders movie count and movie cards", async () => {
    const movie2 = {
      ...movieFixture,
      id: "movie-2",
      title: "The Matrix",
      year: 1999,
      poster_url: "",
    };
    server.use(
      http.get("/api/v1/movies", () =>
        HttpResponse.json(moviesResponse([movieFixture, movie2]))
      )
    );

    renderPage();
    await waitFor(() =>
      expect(screen.getByText("2 movies")).toBeInTheDocument()
    );
    expect(screen.getByAltText("Fight Club")).toBeInTheDocument();
    // Movie without poster shows title as text (may appear multiple times)
    expect(screen.getAllByText("The Matrix").length).toBeGreaterThanOrEqual(1);
  });

  it("has search input", async () => {
    renderPage();
    expect(
      screen.getByPlaceholderText("Search by title…")
    ).toBeInTheDocument();
  });

  it("has filter dropdowns", async () => {
    renderPage();
    const combos = screen.getAllByRole("combobox");
    // At least monitored, status, on disk, sort field
    expect(combos.length).toBeGreaterThanOrEqual(3);
  });

  it("has + Add Movie button", async () => {
    renderPage();
    expect(screen.getByText("+ Add Movie")).toBeInTheDocument();
  });

  it("has view mode toggle buttons", async () => {
    renderPage();
    expect(screen.getByTitle("Grid view")).toBeInTheDocument();
    expect(screen.getByTitle("List view")).toBeInTheDocument();
  });

  it("filters movies by search", async () => {
    const movies = [
      movieFixture,
      { ...movieFixture, id: "m2", title: "Inception", original_title: "Inception", poster_url: "" },
    ];
    server.use(
      http.get("/api/v1/movies", () =>
        HttpResponse.json(moviesResponse(movies))
      )
    );

    renderPage();
    const user = userEvent.setup();

    await waitFor(() =>
      expect(screen.getByText("2 movies")).toBeInTheDocument()
    );

    await user.type(screen.getByPlaceholderText("Search by title…"), "inception");
    await waitFor(() =>
      expect(screen.getByText(/1 of 2 movies/)).toBeInTheDocument()
    );
  });

  describe("sorting", () => {
    // Added in a different order from both title and year, so no sort can
    // pass by landing on another one's order.
    const library = [
      { ...movieFixture, id: "a", title: "Alien", year: 1979, added_at: "2026-02-01T12:00:00Z" },
      { ...movieFixture, id: "b", title: "Brazil", year: 1985, added_at: "2026-03-01T12:00:00Z" },
      { ...movieFixture, id: "c", title: "Casablanca", year: 1942, added_at: "2026-01-01T12:00:00Z" },
    ];

    // The titles on the page, in the order shown.
    const shown = () => screen.getAllByRole("img").map((img) => img.getAttribute("alt"));

    async function renderLibrary() {
      server.use(http.get("/api/v1/movies", () => HttpResponse.json(moviesResponse(library))));
      renderPage();
      await screen.findByText("3 movies");
      return userEvent.setup();
    }

    it("starts by title, A to Z", async () => {
      await renderLibrary();
      expect(shown()).toEqual(["Alien", "Brazil", "Casablanca"]);
      expect(screen.getByRole("button", { name: /Sort direction: A to Z/ })).toHaveTextContent("A→Z");
    });

    it("sorts by date added newest first, and says so", async () => {
      const user = await renderLibrary();
      await user.selectOptions(screen.getByLabelText("Sort by"), "added_at");

      expect(shown()).toEqual(["Brazil", "Alien", "Casablanca"]);
      const direction = screen.getByRole("button", { name: /Sort direction: Newest added first/ });
      expect(direction).toHaveTextContent("Newest");

      await user.click(direction);
      expect(shown()).toEqual(["Casablanca", "Alien", "Brazil"]);
      expect(screen.getByRole("button", { name: /Sort direction: Oldest added first/ })).toHaveTextContent("Oldest");
    });

    it("shows each movie's added date while sorted by it", async () => {
      const user = await renderLibrary();
      expect(screen.queryByText(/^Added /)).not.toBeInTheDocument();

      await user.selectOptions(screen.getByLabelText("Sort by"), "added_at");
      expect(screen.getAllByText(/^Added .*2026/)).toHaveLength(3);
    });

    it("goes back to A to Z when the sort returns to title", async () => {
      const user = await renderLibrary();
      await user.selectOptions(screen.getByLabelText("Sort by"), "added_at");
      await user.selectOptions(screen.getByLabelText("Sort by"), "title");
      expect(shown()).toEqual(["Alien", "Brazil", "Casablanca"]);
    });

    it("keeps the sort order across a reload", async () => {
      const user = await renderLibrary();
      await user.selectOptions(screen.getByLabelText("Sort by"), "added_at");
      await user.click(screen.getByRole("button", { name: /Sort direction: Newest added first/ }));
      expect(shown()).toEqual(["Casablanca", "Alien", "Brazil"]);

      // A reload: the page is thrown away and built again from nothing.
      cleanup();
      renderPage();
      await screen.findByText("3 movies");
      expect(screen.getByLabelText("Sort by")).toHaveValue("added_at");
      expect(screen.getByRole("button", { name: /Sort direction: Oldest added first/ })).toBeInTheDocument();
      expect(shown()).toEqual(["Casablanca", "Alien", "Brazil"]);
    });

    it("does not keep the search across a reload", async () => {
      const user = await renderLibrary();
      await user.type(screen.getByPlaceholderText("Search by title…"), "alien");
      expect(shown()).toEqual(["Alien"]);

      cleanup();
      renderPage();
      await screen.findByText("3 movies");
      expect(screen.getByPlaceholderText("Search by title…")).toHaveValue("");
    });

    it("falls back to title when what was saved is not a sort order", async () => {
      localStorage.setItem("library-sort", '{"sortField":"rating","sortDir":"sideways"}');
      await renderLibrary();
      expect(screen.getByLabelText("Sort by")).toHaveValue("title");
      expect(shown()).toEqual(["Alien", "Brazil", "Casablanca"]);
    });

    it("sorts by year, oldest first", async () => {
      const user = await renderLibrary();
      await user.selectOptions(screen.getByLabelText("Sort by"), "year");
      expect(shown()).toEqual(["Casablanca", "Alien", "Brazil"]);
    });

    it("has an Added column in the list view", async () => {
      const user = await renderLibrary();
      await user.click(screen.getByTitle("List view"));
      expect(screen.getByRole("columnheader", { name: "Added" })).toBeInTheDocument();
    });
  });

  it("shows 'No movies match' when filters exclude all", async () => {
    server.use(
      http.get("/api/v1/movies", () =>
        HttpResponse.json(moviesResponse([movieFixture]))
      )
    );

    renderPage();
    const user = userEvent.setup();

    await waitFor(() =>
      expect(screen.getByText("1 movie")).toBeInTheDocument()
    );

    await user.type(
      screen.getByPlaceholderText("Search by title…"),
      "nonexistent"
    );
    await waitFor(() =>
      expect(
        screen.getByText("No movies match the current filters.")
      ).toBeInTheDocument()
    );
    expect(screen.getByText("Clear filters")).toBeInTheDocument();
  });
});
