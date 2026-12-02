// Vitest setup: extends expect with jest-dom matchers so tests can assert on
// DOM nodes (e.g. toBeInTheDocument). Loaded via vite.config.ts test.setupFiles.
import "@testing-library/jest-dom/vitest";
import { afterEach } from "vitest";

// The home screen remembers the chosen device tab in localStorage (PR-H5).
// Clear it after every test so one test's choice never leaks into the next.
afterEach(() => {
  window.localStorage.clear();
});
