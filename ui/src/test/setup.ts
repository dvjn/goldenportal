import "@testing-library/jest-dom/vitest";
import { cleanup, configure } from "@testing-library/react";
import { afterEach, beforeEach, vi } from "vite-plus/test";
import { clearQueryClients } from "./query-client";

// A page's first render in a test file takes a few hundred milliseconds, and
// over a second when the machine is busy, past Testing Library's one second
// default, so waits allow for that rather than fail on a slow machine. The
// test timeout stays above it, so a stuck wait still fails with its DOM dump.
configure({ asyncUtilTimeout: 5000 });

const requests = vi.hoisted(() => ({ ended: new AbortController() }));

// Tests reach the API at an absolute URL, which jsdom needs. Retries come at
// once rather than after the client's backoff, so a failure shows as soon as
// a fast machine shows it, and a request a test left running ends with the
// test, so it can't answer, retry or time out after it.
vi.mock("@/lib/api", async (importOriginal) => {
  const original = await importOriginal<typeof import("@/lib/api")>();
  const { tracedFetch } = await import("@/lib/tracing");
  const endedWithTest = (signal: AbortSignal) =>
    new Promise<never>((_, reject) =>
      signal.addEventListener("abort", () => reject(signal.reason), { once: true }),
    );
  const api = original.createApi("http://localhost/api/web").extend({
    retry: { delay: () => 0 },
    fetch: (input, init) => {
      const { signal } = requests.ended;
      if (signal.aborted) return Promise.reject(signal.reason);
      // Each file restores the real fetch before this file's teardown runs,
      // so only a stubbed fetch is let through, never the network.
      if (!vi.isMockFunction(globalThis.fetch)) {
        return Promise.reject(new Error("fetch is not stubbed"));
      }
      return Promise.race([tracedFetch(input, init), endedWithTest(signal)]);
    },
  });
  return { ...original, api };
});

Object.defineProperty(window, "matchMedia", {
  writable: true,
  value: vi.fn((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
    addListener: vi.fn(),
    removeListener: vi.fn(),
    dispatchEvent: vi.fn(),
  })),
});

// Radix measures some popovers with ResizeObserver, which jsdom lacks. It is
// assigned rather than stubbed because tests unstub globals after each run.
globalThis.ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
};

// Radix Select uses pointer capture and scrolls the chosen option into view.
Element.prototype.hasPointerCapture ??= () => false;
Element.prototype.releasePointerCapture ??= () => {};
Element.prototype.scrollIntoView ??= () => {};

beforeEach(() => {
  requests.ended = new AbortController();
});

afterEach(() => {
  cleanup();
  requests.ended.abort(new Error("the test ended"));
  clearQueryClients();
  localStorage.clear();
  document.documentElement.className = "";
});
