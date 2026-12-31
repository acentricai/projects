import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./app/App.tsx";
import { ChunkBoundary, ToastProvider } from "./ui/index.ts";
import "./ui/theme.ts";

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <ChunkBoundary full outermost title="Couldn’t show Projects">
      <ToastProvider>
        <App />
      </ToastProvider>
    </ChunkBoundary>
  </StrictMode>,
);
