---
inclusion: fileMatch
fileMatchPattern: "frontend/**/*.ts*"
---

# React and TypeScript conventions for Party Line

Follow the [Rules of React](https://react.dev/reference/rules), the
[Rules of Hooks](https://react.dev/reference/rules/rules-of-hooks), and the rules below.
Where this file and the existing code disagree, match the existing code and say so.

## Stack

React 18 with function components and hooks, TypeScript in `strict` mode, Vite, Vitest with
Testing Library, ESLint (`--max-warnings 0`) and Prettier. No router, no state library, no CSS
framework. Don't add a dependency when a few lines of code will do.

## Components and state

- One component per file, named export, file named after the component (`DialPad.tsx`).
- Keep state as close to where it is used as possible. Lift it only when two siblings need it.
  Derive values during render instead of copying props into state.
- Effects are for syncing with something outside React (WebSocket, audio, timers, media). Every
  effect that starts something cleans it up. Don't use effects to compute values.
- Put pure logic in `src/lib/` as plain functions with their own tests (for example
  `callStateReducer.ts`, `phonebookIndex.ts`). Components stay thin.
- Browser side effects (audio, microphone, clipboard, `fetch`, timers) go behind small
  injectable seams: a prop or option with a browser default, so tests pass a fake. Follow the
  existing pattern (`playSound`, `dtmf`, `copyText`, `voicemail` deps).
- Hidden views stay mounted with the `hidden` attribute when they hold live state (calls,
  playback, drafts). Don't unmount them to hide them.
- All API calls go through `src/lib/api.ts`; all WebSocket message shapes live in
  `src/lib/wsMessages.ts` and must match `server/wsmessages.go`.
- The frontend build has no environment-specific values. URLs come from the backend at runtime.

## TypeScript

- No `any`. Prefer `unknown` plus a type guard at trust boundaries (API responses, WebSocket
  messages). Use discriminated unions for message and state types and handle every case.
- Export types from the module that owns them. Use `import type` for type-only imports.

## Accessibility and styling

- Every control is a real `<button>`, `<input>`, or link with an accessible name. Decorative
  SVG gets `aria-hidden="true"`. Status text uses `role="status"`; errors use `role="alert"`.
- Keyboard operation must work for everything the mouse can do. Follow WAI-ARIA patterns for
  composite widgets (tabs, groups).
- Styles live in `src/index.css`, reuse the `--wp-*` palette variables, and respect
  `prefers-reduced-motion`. Art is CSS and inline SVG. No image or audio files; sounds are
  synthesized with Web Audio.

## Tests

- Test behavior the way a user sees it: query by role and accessible name
  (`getByRole("button", { name: /call/i })`), not by class names or test IDs, unless there is
  no user-visible handle.
- Fix bugs test-first: write the failing test, watch it fail, then fix.
- Before you say a change is done, run from `frontend/`: `npx vitest run`, `npm run lint`,
  `npm run build`, then delete `dist/`.
