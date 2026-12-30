import { Copy, Eye, EyeOff } from "lucide-react";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { Button, copyText, useToast } from "../ui/index.ts";

type Props = {
  title: string;
  description: ReactNode;
  cancelLabel: string;
  busy: boolean;
  cancel: () => void;
  /** Without it, only the description is shown. */
  secret?: {
    /** What it is called on the buttons, such as "key". */
    name: string;
    value: string;
    /** Shown until someone asks for the value. */
    hidden: string;
    /** What can be copied, by its name. */
    copies: { name: string; value: string; icon?: ReactNode }[];
  };
};

/** Something that works once and for a short time: a pairing key or an install command. */
export function Secret({ title, description, cancelLabel, busy, cancel, secret }: Props) {
  const [visible, setVisible] = useState(false);
  const row = useRef<HTMLDivElement>(null);
  const notify = useToast();
  useEffect(() => {
    row.current?.scrollIntoView({ block: "nearest" });
  }, []);

  async function copy(name: string, value: string) {
    if (await copyText(value)) return notify(name[0]!.toUpperCase() + name.slice(1) + " copied");
    setVisible(true);
    notify("Couldn’t copy. Copy it manually.", true);
  }

  return (
    <div ref={row} className="settings-row secret-row">
      <div className="flex between">
        <span>{title}</span>
        <Button kind="ghost" disabled={busy} onClick={cancel}>
          {cancelLabel}
        </Button>
      </div>
      <div className="setting-label">
        <p>{description}</p>
      </div>
      {secret && (
        <div className="flex secret-actions">
          <div className="setting-code flex">
            <code>{visible ? secret.value : secret.hidden}</code>
            <Button
              kind="ghost"
              size="icon"
              aria-label={(visible ? "Hide " : "Show ") + secret.name}
              onClick={() => setVisible(!visible)}
            >
              {visible ? <EyeOff /> : <Eye />}
            </Button>
          </div>
          {secret.copies.map(({ name, value, icon }) => (
            <Button key={name} onClick={() => void copy(name, value)}>
              {icon ?? <Copy aria-hidden="true" />}
              Copy {name}
            </Button>
          ))}
        </div>
      )}
    </div>
  );
}

/** The time of day at which something stops working. */
export const clock = (at: number | string) =>
  new Date(at).toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });
