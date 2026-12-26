// A release name usually opens with the movie's title and year, which every
// row in a search shares, and ends with what tells the rows apart: resolution,
// source, codec, group. splitReleaseName finds where the shared opening ends.

const WORD = /[\p{L}\p{N}']+/gu;

// fold makes "Amélie", "AMELIE" and "Schindler's" / "Schindlers" compare equal.
function fold(word: string): string {
  return word
    .normalize("NFD")
    .replace(/[\u0300-\u036f]/g, "")
    .replace(/'/g, "")
    .toLowerCase();
}

function words(text: string): { word: string; end: number }[] {
  return [...text.matchAll(WORD)]
    .map((m) => ({ word: fold(m[0]), end: m.index + m[0].length }))
    .filter((w) => w.word !== "");
}

function leadLength(name: string, title: string, year?: number): number {
  const want = words(title);
  const have = words(name);
  if (want.length === 0 || have.length < want.length) return 0;
  for (let i = 0; i < want.length; i++) {
    if (have[i].word !== want[i].word) return 0;
  }
  let end = have[want.length - 1].end;
  const next = have[want.length];
  if (year && next && next.word === String(year)) {
    end = next.end;
    // Take the bracket that closes "(1999)" or "[1999]" with the year.
    if (name[end] === ")" || name[end] === "]") end++;
  }
  return end;
}

// splitReleaseName returns the release name in two parts: the opening that
// repeats one of the given movie titles (and the year, when it follows), and
// the rest. The opening is empty when the name starts with none of the
// titles, or is nothing but a title.
export function splitReleaseName(
  name: string,
  titles: (string | undefined)[],
  year?: number,
): { lead: string; rest: string } {
  let end = 0;
  for (const t of titles) {
    if (t) end = Math.max(end, leadLength(name, t, year));
  }
  if (end >= name.length) end = 0;
  return { lead: name.slice(0, end), rest: name.slice(end) };
}
