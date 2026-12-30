import { useMemo, useRef, type ReactNode } from "react";
import Prism from "prismjs";
import "prismjs/components/prism-bash";

// Keep the textarea responsible for input, selection, undo and accessibility.
// Only render text and token spans behind it, even for pasted HTML.
function tokens(value: Prism.TokenStream, key = 0): ReactNode {
  if (typeof value === "string") return value;
  if (Array.isArray(value)) return value.map(tokens);
  return (
    <span key={key} className={"sh-" + value.type}>
      {tokens(value.content)}
    </span>
  );
}

function highlight(value: string) {
  // Large generated scripts should stay editable without running a grammar
  // over up to a megabyte of text on every keystroke.
  if (value.length > 65536) return value;
  try {
    return tokens(Prism.tokenize(value, Prism.languages.bash));
  } catch {
    return value;
  }
}

export function ScriptEditor({
  label = "Machine setup script",
  placeholder = "# Runs once on each new machine",
  readOnly = false,
  value,
  onChange,
  save,
}: {
  label?: string;
  placeholder?: string;
  readOnly?: boolean;
  value: string;
  onChange: (script: string) => void;
  save: () => void;
}) {
  const code = useRef<HTMLPreElement>(null);
  const gutter = useRef<HTMLPreElement>(null);
  const painted = useMemo(() => highlight(value), [value]);
  const count = value.split("\n").length;
  const numbers = useMemo(
    () =>
      count <= 10000
        ? Array.from({ length: count }, (_, i) => i + 1).join("\n")
        : "",
    [count],
  );

  return (
    <div className="settings-card script-editor">
      {numbers && (
        <div aria-hidden="true" className="script-gutter">
          <pre ref={gutter}>{numbers}</pre>
        </div>
      )}
      <div className="script-body grow">
        <pre aria-hidden="true" ref={code}>
          {painted}
          {"\n"}
        </pre>
        <textarea
          aria-label={label}
          readOnly={readOnly}
          autoCapitalize="off"
          autoCorrect="off"
          autoComplete="off"
          spellCheck={false}
          placeholder={placeholder}
          wrap="off"
          value={value}
          onChange={(e) => onChange(e.currentTarget.value)}
          onScroll={(e) => {
            const { scrollTop, scrollLeft } = e.currentTarget;
            if (code.current)
              code.current.style.transform = `translate(${-scrollLeft}px, ${-scrollTop}px)`;
            if (gutter.current)
              gutter.current.style.transform = `translateY(${-scrollTop}px)`;
          }}
          onBlur={save}
          onKeyDown={(e) => {
            if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "s") {
              e.preventDefault();
              save();
            }
          }}
        />
      </div>
    </div>
  );
}
