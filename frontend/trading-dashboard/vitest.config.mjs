import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import { fileURLToPath } from "url";

export default defineConfig({
  plugins: [react({ include: /\.(js|jsx)$/ })],
  oxc: { include: /\.(js|jsx)$/, lang: "jsx" },
  resolve: { alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) } },
  test: { environment: "jsdom", setupFiles: ["./vitest.setup.js"], globals: true, include: ["src/**/*.test.{js,jsx}"] },
});
