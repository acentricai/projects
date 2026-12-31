import * as Dialog from "@radix-ui/react-dialog";
import { Component, useEffect, type ReactNode } from "react";
import { Button } from "./button.tsx";

type Props = {
  /** Resets the boundary when navigating to a different target. */
  resetKey?: string;
  title: string;
  backLabel?: string;
  onBack?: () => void;
  /** Renders as a modal dialog overlay (for lazy-loaded modals). */
  modal?: boolean;
  /** Lets Escape trigger onBack on non-modal full-page screens. */
  escape?: boolean;
  /** Centers across the full viewport for top-level screens. */
  full?: boolean;
  /** Around everything. It also gets mistakes that have nothing to do with a new version. */
  outermost?: boolean;
  children: ReactNode;
};

type State = { failed: boolean };

/**
 * Catches failed lazy-chunk loads (for example when an open tab asks for an
 * old hashed asset after an upgrade) locally, so the rest of the app and any
 * unsent drafts stay intact.
 */
export class ChunkBoundary extends Component<Props, State> {
  override state: State = { failed: false };

  static getDerivedStateFromError(): State {
    return { failed: true };
  }

  override componentDidUpdate(prev: Props) {
    if (this.state.failed && prev.resetKey !== this.props.resetKey) {
      this.setState({ failed: false });
    }
  }

  override render() {
    if (!this.state.failed) return this.props.children;
    const { title, backLabel = "Back", onBack, modal, escape, full, outermost } = this.props;
    return <Fallback title={title} backLabel={backLabel} onBack={onBack} modal={modal} escape={escape} full={full} outermost={outermost} />;
  }
}

function Fallback({
  title,
  backLabel,
  onBack,
  modal,
  escape,
  full,
  outermost,
}: {
  title: string;
  backLabel: string;
  onBack?: () => void;
  modal?: boolean;
  escape?: boolean;
  full?: boolean;
  outermost?: boolean;
}) {
  useEffect(() => {
    if (!onBack || modal || !escape) return;
    function onKey(event: KeyboardEvent) {
      if (event.key === "Escape" && !event.defaultPrevented) {
        event.preventDefault();
        onBack?.();
      }
    }
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [onBack, modal, escape]);

  const message = outermost
    ? "Reload this page to continue."
    : onBack
      ? "A newer version of Projects is available. Reload this page to open it, or go back to keep any unsent drafts."
      : "A newer version of Projects is available. Reload this page to continue.";

  if (modal) {
    return (
      <Dialog.Root open onOpenChange={(open) => !open && onBack?.()}>
        <Dialog.Portal>
          <Dialog.Overlay className="ade-scrim">
            <Dialog.Content className="ade-dialog">
              <Dialog.Title>{title}</Dialog.Title>
              <Dialog.Description className="ade-chunk-text">{message}</Dialog.Description>
              <footer className="flex">
                {onBack && (
                  <Dialog.Close asChild>
                    <Button kind="outline">{backLabel}</Button>
                  </Dialog.Close>
                )}
                <Button kind="primary" onClick={() => location.reload()}>
                  Reload page
                </Button>
              </footer>
            </Dialog.Content>
          </Dialog.Overlay>
        </Dialog.Portal>
      </Dialog.Root>
    );
  }

  return (
    <div className="ade-chunk-fallback" role="alert" data-full={full || undefined}>
      <h2>{title}</h2>
      <p>{message}</p>
      <div className="ade-chunk-actions flex">
        {onBack && (
          <Button kind="outline" onClick={onBack} autoFocus>
            {backLabel}
          </Button>
        )}
        <Button kind="primary" onClick={() => location.reload()} autoFocus={full && !onBack}>
          Reload page
        </Button>
      </div>
    </div>
  );
}
