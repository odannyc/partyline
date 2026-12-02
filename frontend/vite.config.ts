/// <reference types="vitest/config" />
import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// Vite config for the Party Line retro-handset frontend. The dev server proxies
// API and WebSocket traffic to the Go backend so the SPA and backend share an
// origin during local development (and inside docker compose).
export default defineConfig({
  plugins: [react()],
  server: {
    host: true,
    port: 5173,
    proxy: {
      "/api": {
        target: process.env.PARTYLINE_API_URL ?? "http://localhost:8080",
        changeOrigin: true,
      },
      "/ws": {
        target: process.env.PARTYLINE_API_URL ?? "http://localhost:8080",
        ws: true,
        changeOrigin: true,
      },
    },
  },
  test: {
    globals: true,
    environment: "jsdom",
    setupFiles: ["./src/setupTests.ts"],
  },
});
