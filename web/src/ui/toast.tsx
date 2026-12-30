import * as N from "@radix-ui/react-toast";
import { CheckCircle2, TriangleAlert, X } from "lucide-react";
import { createContext, useContext, useState, type ReactNode } from "react";
import { Button } from "./button.tsx";

/** Shows a message in place of the last one. Null takes that one away. */
type Notify = (message: string | null, error?: boolean, icon?: ReactNode) => void;
const Notice = createContext<Notify>(() => {});
/** Returns the function that shows a message. */
export const useToast = () => useContext(Notice);

let next = 0;

export function ToastProvider({ children }: { children: ReactNode }) {
  const [notice, set] = useState<{
    message: string;
    error?: boolean;
    icon?: ReactNode;
    id: number;
    open: boolean;
  }>();
  // The time of a message can be up after the next one is set. Then it may not close that one.
  const close = (id?: number) =>
    set((last) => (last && (id === undefined || last.id === id) ? { ...last, open: false } : last));
  return (
    <N.Provider duration={3400}>
      <Notice.Provider
        value={(message, error, icon) =>
          message === null
            ? close()
            : set({ message, error, icon, id: next++, open: true })
        }
      >
        {children}
      </Notice.Provider>
      {notice && (
        <N.Root
          key={notice.id}
          open={notice.open}
          onOpenChange={(open) => !open && close(notice.id)}
          className="ade-toast flex"
        >
          {notice.error ? (
            <TriangleAlert className="red" />
          ) : (
            (notice.icon ?? <CheckCircle2 />)
          )}
          <N.Title className="grow">{notice.message}</N.Title>
          <N.Close asChild>
            <Button kind="ghost" size="icon" aria-label="Dismiss">
              <X />
            </Button>
          </N.Close>
        </N.Root>
      )}
      <N.Viewport className="ade-toasts" />
    </N.Provider>
  );
}
