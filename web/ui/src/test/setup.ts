import "@testing-library/jest-dom/vitest";
import { cleanup } from "@testing-library/react";
import { Storage } from "happy-dom";
import { afterAll, afterEach, beforeAll } from "vitest";
import { server } from "./handlers";

// Node 25 and later have a localStorage and sessionStorage of their own,
// which hide happy-dom's and do not work unless Node is started with
// --localstorage-file. The tests use the browser's, so put happy-dom's
// back.
for (const name of ["localStorage", "sessionStorage"] as const) {
  Object.defineProperty(globalThis, name, {
    value: new Storage(),
    configurable: true,
    writable: true,
  });
}

beforeAll(() => {
  server.listen({ onUnhandledRequest: "error" });
});

afterEach(() => {
  server.resetHandlers();
  cleanup();
  localStorage.clear();
});

afterAll(() => {
  server.close();
});
