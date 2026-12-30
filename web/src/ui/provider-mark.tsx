import claude from "./claude.svg";
import type { ProviderId } from "./providers.ts";

export function ProviderMark({ provider }: { provider: ProviderId }) {
  const size = { width: 20, height: 20 };
  if (provider === "claude") return <img src={claude} alt="" {...size} />;
  return (
    <svg aria-hidden="true" viewBox="0 0 24 24" {...size}>
      {provider === "codex" ? (
        <>
          <path
            fill="#779bff"
            d="M8.1 2.4a6 6 0 0 1 8 .5 6.5 6.5 0 0 1 5.8 7.4 6.8 6.8 0 0 1-4.9 9.3 6 6 0 0 1-8.7 1.1 6.5 6.5 0 0 1-6.1-7.5 6.4 6.4 0 0 1 5.9-10.8Z"
          />
          <path
            d="m6 8 3 3-3 3m6 0h5"
            stroke="#172444"
            strokeWidth="1.8"
            strokeLinejoin="round"
            fill="none"
          />
        </>
      ) : (
        <path
          fill="#8898f8"
          d="M12 0Q13 11 24 12 13 13 12 24 11 13 0 12 11 11 12 0Z"
        />
      )}
    </svg>
  );
}
