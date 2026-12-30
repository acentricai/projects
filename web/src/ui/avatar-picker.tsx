import { useRef, useState, type ReactNode } from "react";
import { ImageUp } from "lucide-react";
import { CallError } from "../api/client.ts";
import type { AvatarLook } from "./avatar.tsx";
import { Button } from "./button.tsx";
import { shrinkPicture } from "./picture.ts";

export function AvatarPicker({
  avatar,
  label,
  children,
  save,
  update,
}: {
  avatar: AvatarLook;
  label: "Project" | "Profile";
  /** The current picture, shown beside the gradients. */
  children: ReactNode;
  save: (message: string, change: () => Promise<AvatarLook>) => void;
  update: (avatar: AvatarLook) => Promise<AvatarLook>;
}) {
  const input = useRef<HTMLInputElement>(null);
  const [busy, setBusy] = useState(false);

  function upload(file: File) {
    save(label + " avatar updated", async () => {
      setBusy(true);
      try {
        const picture = await shrinkPicture(file);
        if (!picture) throw new CallError("invalid", "Can’t read that image. Try another.");
        return await update({ picture });
      } finally {
        setBusy(false);
      }
    });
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
                if (!selected) save(label + " avatar updated", () => update({ gradient: n }));
              }}
            />
          );
        })}
        {avatar.picture && children}
      </div>
      <Button
        id={label === "Profile" ? "owner-upload" : undefined}
        busy={busy}
        onClick={() => input.current?.click()}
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
          if (file) upload(file);
        }}
      />
    </div>
  );
}
