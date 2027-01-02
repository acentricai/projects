import react from "@vitejs/plugin-react";
import { defineConfig, type ProxyOptions } from "vite";

// make dev starts Core on this address.
const core: ProxyOptions = {
  target: "http://127.0.0.1:8788",
  configure(proxy) {
    // Vite would keep a stream to the browser open after Core has closed its side.
    proxy.on("proxyRes", (from, _, to) => from.on("close", () => from.complete || to.destroy()));
  },
};

export default defineConfig({
  plugins: [react()],
  server: { host: "127.0.0.1", port: 5191, strictPort: true, proxy: { "/api": core, "/v1": core } },
});
