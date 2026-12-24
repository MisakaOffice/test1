import { resolve } from "node:path";
import vue from "@vitejs/plugin-vue";
import { defineConfig } from "vite";

// Browser-only preview of the CloudOS renderer: `npm run preview:cloudos`.
// No Electron, no Go runtime; `?cloudos=preview` injects in-memory fixtures.
export default defineConfig({
  root: ".",
  plugins: [vue()],
  resolve: { alias: { "@": resolve(__dirname, "src") } },
  server: { port: 5180, strictPort: true, open: "/?cloudos=preview" }
});
