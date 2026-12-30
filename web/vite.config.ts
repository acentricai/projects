import react from "@vitejs/plugin-react";
import { defineConfig, type ProxyOptions } from "vite";

// make dev starts Gateway on this address.
const gateway: ProxyOptions = {
  target: "http://127.0.0.1:8788",
  configure(proxy) {
    // Vite would keep a stream to the browser open after Gateway has closed its side.
    proxy.on("proxyRes", (from, _, to) => from.on("close", () => from.complete || to.destroy()));
  },
};

export default defineConfig({
  plugins: [react()],
  server: { host: "127.0.0.1", port: 5191, strictPort: true, proxy: { "/api": gateway, "/v1": gateway } },
});
