import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// In development the API runs separately; send /v1 calls to it.
export default defineConfig({
  plugins: [react()],
  server: {
    proxy: { "/v1": process.env.TARPIT_CONTROL ?? "http://localhost:8081" },
  },
  build: { outDir: "dist/app", emptyOutDir: true, sourcemap: false },
});
