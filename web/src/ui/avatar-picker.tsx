import { useRef, useState, type ReactNode } from "react";
import { ImageUp } from "lucide-react";
import type { AvatarLook } from "./avatar.tsx";
import { Button } from "./button.tsx";
import { shrinkPicture } from "./picture.ts";
import { useToast } from "./toast.tsx";

export function AvatarPicker({
  avatar,
  label,
  children,
  save,
}: {
  avatar: AvatarLook;
  label: "Project" | "Profile";
  /** The current picture, shown beside the gradients. */
  children: ReactNode;
  /** Takes another gradient, or a new picture as a small PNG in base64. */
  save: (avatar: AvatarLook) => void;
}) {
  const input = useRef<HTMLInputElement>(null);
  /** From when the file dialog was opened, so that a change since then is not overwritten. */
  const opened = useRef<typeof save>(undefined);
  const [busy, setBusy] = useState(false);
  const notify = useToast();

  async function upload(file: File, save: (avatar: AvatarLook) => void) {
    setBusy(true);
    const picture = await shrinkPicture(file);
    setBusy(false);
    if (picture) save({ picture });
    else notify("Can’t read that image. Try another.", true);
  }

  return (
    <div className="avatar-picker flex">
      <div
        className="avatar-options flex"
        role="group"
        aria-label={label + " avatar options"}
      >
        {[0, 1, 2, 3, 4, 5].map((n) => {
          const selected = !avatar.picture && n === avatar.gradient;
          return (
            <button
              type="button"
              key={n}
              className={"avatar project-gradient a" + n}
              aria-label={"Gradient " + (n + 1)}
              aria-pressed={selected}
              disabled={busy}
              onClick={() => {
                if (!selected) save({ gradient: n });
              }}
            />
          );
        })}
        {avatar.picture && children}
      </div>
      <Button
        id={label === "Profile" ? "owner-upload" : undefined}
        busy={busy}
        onClick={() => {
          opened.current = save;
          input.current?.click();
        }}
      >
        {!busy && <ImageUp aria-hidden="true" />}
        {busy ? "Uploading…" : "Upload image"}
      </Button>
      <input
        ref={input}
        hidden
        type="file"
        accept="image/png,image/jpeg,image/webp,image/gif,image/avif"
        aria-label={label + " image"}
        onChange={(e) => {
          const file = e.target.files?.[0];
          e.target.value = "";
          if (file) void upload(file, opened.current ?? save);
        }}
      />
    </div>
  );
}
