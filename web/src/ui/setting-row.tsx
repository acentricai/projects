import type { ReactNode } from "react";
import "./settings.css";

/** One setting, with its name on the left. */
export function SettingRow({
  name,
  htmlFor,
  description,
  children,
}: {
  name: string;
  htmlFor?: string;
  description?: string;
  children: ReactNode;
}) {
  return (
    <div className="settings-row">
      <div className="setting-label grow">
        {htmlFor ? (
          <label htmlFor={htmlFor}>{name}</label>
        ) : (
          <span>{name}</span>
        )}
        {description && <p>{description}</p>}
      </div>
      {children}
    </div>
  );
}
