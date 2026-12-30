import { setTheme, useTheme } from "../ui/theme.ts";

function Preview({ tone }: { tone: "light" | "dark" }) {
  return (
    <span className={"theme-sample " + tone}>
      <span className="sample-rail" />
      <span className="sample-body">
        <span />
        <span />
        <span />
      </span>
    </span>
  );
}

export function ThemePicker() {
  const theme = useTheme();
  return (
    <div className="settings-row theme-row">
      <span className="setting-label grow" id="theme-label">
        Theme
      </span>
      <div
        className="theme-options"
        role="radiogroup"
        aria-labelledby="theme-label"
      >
        {(["light", "dark", "system"] as const).map((value) => (
          <label key={value}>
            <input
              className="sr-only"
              type="radio"
              name="theme"
              value={value}
              checked={theme === value}
              onChange={() => setTheme(value)}
            />
            <span className="theme-preview" aria-hidden="true">
              {value !== "dark" && <Preview tone="light" />}
              {value !== "light" && <Preview tone="dark" />}
            </span>
            {value === "light" ? "Light" : value === "dark" ? "Dark" : "System"}
          </label>
        ))}
      </div>
    </div>
  );
}
