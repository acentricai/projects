import type { ComponentProps, ReactNode } from "react";
import mark from "./mark.svg";
import "./welcome.css";

/** A full page with the mark, a heading and one thing to do. */
export function Welcome({
  title,
  state,
  logo,
  children,
}: {
  title: string;
  /** The mark spins faster while busy, and is grey and still when offline. */
  state?: "busy" | "offline";
  /** Shown instead of the mark, for a page about another service. */
  logo?: ReactNode;
  children?: ReactNode;
}) {
  return (
    <main className="ade-welcome">
      <span className="welcome-mark" data-state={state}>
        {logo ?? <img src={mark} alt="" width="44" height="44" />}
      </span>
      <h1>{title}</h1>
      {children}
    </main>
  );
}

/** The form below the heading. Its buttons take the full width. */
export function WelcomeForm(props: ComponentProps<"form">) {
  return <form {...props} className="welcome-form" />;
}
