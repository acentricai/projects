import type { Change, ChangesStart } from "./generated.ts";

const reconnectAfter = 3000;

/** The part of EventSource that is used here. */
export type Source = {
  onmessage: ((event: MessageEvent) => void) | null;
  onerror: ((event: Event) => void) | null;
  addEventListener(type: string, listener: (event: MessageEvent) => void): void;
  close(): void;
};
export type Connect = (url: string) => Source;
const eventSource: Connect = (url) => new EventSource(url);

type Handlers = {
  url: () => string;
  /** Runs for every connection, before its events. */
  wire: (source: Source) => void;
  lost: () => void;
};

/**
 * Keeps a stream of events open. EventSource gives up when it gets an error
 * page, for example while Core restarts, so connecting again happens here.
 */
function keepOpen(connect: Connect, { url, wire, lost }: Handlers) {
  let source: Source | undefined;
  let timer: ReturnType<typeof setTimeout>;
  function open() {
    source = connect(url());
    wire(source);
    source.onerror = () => {
      source?.close();
      source = undefined;
      timer = setTimeout(open, reconnectAfter);
      lost();
    };
  }
  open();
  return () => {
    clearTimeout(timer);
    source?.close();
  };
}

/**
 * Follows the changes in Core. After a lost connection it continues from the
 * last number. started runs on every connection: what changed before the first
 * one, or without a number, such as a Machine going offline, was not announced.
 */
export function followChanges(
  on: { started: (number: number) => void; change: (change: Change) => void; lost: () => void },
  connect: Connect = eventSource,
) {
  let last: number | undefined;
  return keepOpen(connect, {
    url: () => "/v1/changes" + (last === undefined ? "" : "?after=" + last),
    lost: on.lost,
    wire(source) {
      source.addEventListener("start", (event) => {
        last = (JSON.parse(event.data) as ChangesStart).number;
        on.started(last);
      });
      source.onmessage = (event) => {
        const change = JSON.parse(event.data) as Change;
        last = change.number;
        on.change(change);
      };
    },
  });
}

/** Follows Gateway's list of paired browsers. */
export function followDevices(
  on: { changed: (deviceId?: string) => void; signedOut: () => void; lost: () => void },
  connect: Connect = eventSource,
) {
  return keepOpen(connect, {
    url: () => "/api/devices/events",
    lost: on.lost,
    wire(source) {
      source.onmessage = (event) => {
        if (event.data === "signed_out") on.signedOut();
        else on.changed(event.lastEventId || undefined);
      };
    },
  });
}
