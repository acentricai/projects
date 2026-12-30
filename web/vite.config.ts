import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// make dev starts Gateway on this address.
const gateway = "http://127.0.0.1:8788";

export default defineConfig({
  plugins: [react()],
  server: { host: "127.0.0.1", port: 5191, strictPort: true, proxy: { "/api": gateway, "/v1": gateway } },
});
