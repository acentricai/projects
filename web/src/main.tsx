import { StrictMode, useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import { call } from "./api/client.ts";
import type { Status } from "./api/generated.ts";

function App() {
  const [status, setStatus] = useState<Status>();
  const [problem, setProblem] = useState("");
  useEffect(() => {
    call("GET /v1/status", {}).then(setStatus, (e: Error) => setProblem(e.message));
  }, []);
  if (problem) return <p>Core does not answer: {problem}</p>;
  if (!status) return <p>Connecting…</p>;
  return (
    <p>
      Core {status.version} runs since {new Date(status.started_at).toLocaleString()}.
    </p>
  );
}

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
