import { useEffect, useRef, useState } from "react";
import { LoaderCircle, Paperclip, Plus, Send, X } from "lucide-react";
import { useToast } from "../ui/index.ts";
import "./composer.css";

const examples = [
  "Plan the next release",
  "Find the cause of the failing tests",
  "Add keyboard shortcuts to the sidebar",
  "Explain how authentication works",
  "Review my changes before I commit",
];

function useExample(empty: boolean) {
  const [index, setIndex] = useState(0);
  useEffect(() => {
    if (!empty) return;
    const reduce = matchMedia("(prefers-reduced-motion: reduce)");
    let timer: number | undefined;
    function sync() {
      window.clearInterval(timer);
      if (!reduce.matches) {
        timer = window.setInterval(
          () => setIndex((i) => (i + 1) % examples.length),
          3600,
        );
      }
    }
    sync();
    reduce.addEventListener("change", sync);
    return () => {
      window.clearInterval(timer);
      reduce.removeEventListener("change", sync);
    };
  }, [empty]);
  return examples[index]!;
}

export function Composer({
  text,
  setText,
  onSend,
  input,
  picker,
  onSettings,
  files,
  setFiles,
  disabled,
  sending,
}: {
  input: React.RefObject<HTMLTextAreaElement | null>;
  text: string;
  setText: (text: string) => void;
  onSend: (prompt: string) => void;
  picker: React.ReactNode;
  onSettings: () => void;
  files: File[];
  setFiles: (files: File[]) => void;
  disabled: boolean;
  sending: boolean;
}) {
  const upload = useRef<HTMLInputElement>(null);
  const example = useExample(!text);

  const notify = useToast();
  function submit() {
    if (disabled) return;
    if (files.length && !text.trim())
      notify("Add a message to send these files.");
    if (text.trim()) onSend(text.trim());
    else input.current?.focus();
  }
  return (
    <div className="prompt-wrap">
      <form
        className="prompt-box"
        aria-label="Prompt composer"
        onSubmit={(e) => {
          e.preventDefault();
          submit();
        }}
      >
        <input
          hidden
          ref={upload}
          type="file"
          multiple
          aria-label="Attach files"
          onChange={(e) => {
            const added = Array.from(e.target.files ?? []);
            e.target.value = "";
            if (added.some((f) => f.size > 64 * 1024 * 1024))
              return notify("Each file can be up to 64 MB.", true);
            if (files.length + added.length > 256)
              return notify("Attach up to 256 files at a time.", true);
            if (added.length) setFiles([...files, ...added]);
            input.current?.focus();
          }}
        />
        {!!files.length && (
          <div className="chat-files flex">
            {files.map((file, i) => (
              <button
                key={i}
                type="button"
                disabled={sending}
                aria-label={"Remove " + file.name}
                onClick={() => setFiles(files.filter((_, j) => i !== j))}
                className="flex"
              >
                <Paperclip />
                <span>{file.name}</span>
                <X />
              </button>
            ))}
          </div>
        )}
        <div className="prompt-editor">
          {!text && (
            <span className="prompt-hint" aria-hidden="true">
              <span key={example}>
                {example}
                <kbd>Tab</kbd>
              </span>
            </span>
          )}
          <textarea
            aria-label="Message"
            rows={2}
            ref={input}
            value={text}
            readOnly={sending}
            onChange={(e) => setText(e.target.value)}
            onKeyDown={(e) => {
              if (
                sending ||
                e.nativeEvent.isComposing ||
                e.shiftKey ||
                e.metaKey ||
                e.altKey ||
                e.ctrlKey
              )
                return;
              if (e.key === "Tab" && !text) {
                e.preventDefault();
                setText(example);
              }
              if (e.key === "Enter") {
                e.preventDefault();
                submit();
              }
            }}
          />
        </div>
        <div className="prompt-tools flex between">
          <div className="prompt-actions flex">
            <button
              type="button"
              className="prompt-icon"
              aria-label="Add"
              disabled={sending}
              onClick={() => upload.current?.click()}
            >
              <Plus />
            </button>
            <button
              type="button"
              className="prompt-icon"
              aria-label="Composer settings"
              disabled={disabled}
              onClick={onSettings}
            >
              <svg
                aria-hidden="true"
                width="16"
                height="16"
                viewBox="0 0 16 16"
                fill="none"
                stroke="currentColor"
                strokeLinecap="round"
              >
                <path d="M5 3v1.25M5 7.75V13M11 3v6M11 12.5v.5" />
                <circle cx="5" cy="6" r="1.75" />
                <circle cx="11" cy="10.75" r="1.75" />
              </svg>
            </button>
            <span className="prompt-divider" aria-hidden="true" />
            {picker}
          </div>
          <div className="prompt-submit flex">
            <button
              type="submit"
              className="prompt-send"
              disabled={disabled}
              aria-label="Send message"
            >
              {sending ? (
                <LoaderCircle className="spin" />
              ) : (
                <Send fill="currentColor" />
              )}
            </button>
          </div>
        </div>
      </form>
    </div>
  );
}
