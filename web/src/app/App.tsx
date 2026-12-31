import { lazy, Suspense, useCallback, useEffect, useState } from "react";
import { CallError } from "../api/client.ts";
import { readSession, type Device } from "../api/session.ts";
import { forgetDrafts } from "../chat/index.tsx";
import { suggestName } from "../pair/device-name.ts";

const Pair = lazy(() => import("../pair/Pair.tsx").then((m) => ({ default: m.Pair })));
import { ChunkBoundary, Welcome } from "../ui/index.ts";
import { Connected } from "./Connected.tsx";

const nameKey = "projects-device-name";
const retryAfter = 3000;

/** Takes the pairing key out of the address at once, so that it never stays in the history. */
function takeKey() {
  const fragment = location.hash;
  if (fragment) history.replaceState(null, "", location.pathname);
  return fragment.slice(1);
}

function previousName() {
  try {
    return localStorage.getItem(nameKey);
  } catch {
    return null;
  }
}

/** Shows the product to a paired browser and the pairing screen to others. */
export function App() {
  const [key, setKey] = useState(takeKey);
  const [state, setState] = useState<Device | "loading" | "offline" | "pair">("loading");
  const exit = useCallback(() => {
    history.replaceState(null, "", "/pair");
    setState("pair");
  }, []);

  function enter(device: Device) {
    try {
      localStorage.setItem(nameKey, device.name);
    } catch {
      // The name is only a suggestion for the next time.
    }
    if (location.pathname === "/pair") history.replaceState(null, "", "/");
    setKey("");
    setState(device);
  }

  useEffect(() => {
    const stopped = new AbortController();
    let timer: number;
    async function check() {
      try {
        const device = await readSession(stopped.signal);
        if (!stopped.signal.aborted) enter(device);
      } catch (error) {
        if (stopped.signal.aborted) return;
        if (error instanceof CallError && error.code === "signed_out") return exit();
        setState("offline");
        timer = window.setTimeout(check, retryAfter);
      }
    }
    void check();
    return () => {
      stopped.abort();
      clearTimeout(timer);
    };
  }, [exit]);

  // Whoever pairs next in this tab may be somebody else.
  useEffect(() => {
    if (state === "pair") forgetDrafts();
  }, [state]);

  // A pairing link can be opened in a tab that already shows the client.
  useEffect(() => {
    function read() {
      const next = takeKey();
      if (state === "pair" && next) setKey(next);
    }
    addEventListener("hashchange", read);
    return () => removeEventListener("hashchange", read);
  }, [state]);

  if (state === "loading") return null;
  if (state === "offline") return <Welcome title="Can’t reach your core" state="offline" />;
  if (state === "pair") {
    const lastName = previousName();
    return (
      <ChunkBoundary full title="Couldn’t open pairing">
        <Suspense fallback={null}>
          <Pair
            key={key}
            initial={key}
            suggested={lastName || suggestName(navigator.userAgent)}
            returning={!!lastName}
            onPaired={enter}
          />
        </Suspense>
      </ChunkBoundary>
    );
  }
  return <Connected key={state.id} device={state} onExit={exit} />;
}
