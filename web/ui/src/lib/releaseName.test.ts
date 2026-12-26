import { describe, expect, it } from "vitest";
import { splitReleaseName } from "./releaseName";

describe("splitReleaseName", () => {
  it("splits after the title and year", () => {
    expect(splitReleaseName("Fight.Club.1999.1080p.BluRay.x264-GRP", ["Fight Club"], 1999)).toEqual({
      lead: "Fight.Club.1999",
      rest: ".1080p.BluRay.x264-GRP",
    });
  });

  it("splits after the title when the year is missing or different", () => {
    expect(splitReleaseName("Fight.Club.REMASTERED.1080p", ["Fight Club"], 1999).lead).toBe("Fight.Club");
    expect(splitReleaseName("Fight.Club.2000.1080p", ["Fight Club"], 1999).lead).toBe("Fight.Club");
  });

  it("takes the closing bracket with a bracketed year", () => {
    expect(splitReleaseName("Fight Club (1999) [1080p]", ["Fight Club"], 1999)).toEqual({
      lead: "Fight Club (1999)",
      rest: " [1080p]",
    });
  });

  it("ignores case, accents, apostrophes and punctuation in the title", () => {
    expect(splitReleaseName("amelie.2001.720p", ["Amélie"], 2001).lead).toBe("amelie.2001");
    expect(splitReleaseName("Schindlers.List.1993.2160p", ["Schindler's List"], 1993).lead).toBe(
      "Schindlers.List.1993",
    );
    expect(splitReleaseName("Spider-Man.No.Way.Home.2021.1080p", ["Spider-Man: No Way Home"], 2021).lead).toBe(
      "Spider-Man.No.Way.Home.2021",
    );
  });

  it("uses whichever title matches", () => {
    expect(
      splitReleaseName("Le.Fabuleux.Destin.d'Amelie.Poulain.2001.1080p", [
        "Amélie",
        "Le Fabuleux Destin d'Amélie Poulain",
      ], 2001).lead,
    ).toBe("Le.Fabuleux.Destin.d'Amelie.Poulain.2001");
  });

  it("leaves the name whole when it does not start with the title", () => {
    expect(splitReleaseName("[Group] Fight.Club.1999.1080p", ["Fight Club"], 1999)).toEqual({
      lead: "",
      rest: "[Group] Fight.Club.1999.1080p",
    });
    expect(splitReleaseName("Fight.Night.2004.1080p", ["Fight Club"], 1999).lead).toBe("");
    expect(splitReleaseName("Fight.Club.1999", [undefined, ""], 1999).lead).toBe("");
  });

  it("leaves the name whole when it is nothing but the title", () => {
    expect(splitReleaseName("Fight Club 1999", ["Fight Club"], 1999)).toEqual({
      lead: "",
      rest: "Fight Club 1999",
    });
  });
});
