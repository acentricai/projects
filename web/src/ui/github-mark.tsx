import "./github.css";

export function GitHubMark() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" aria-hidden="true">
      <path
        fill="currentColor"
        d="M12 .7a11.6 11.6 0 0 0-3.67 22.6c.58.1.79-.25.79-.56v-2.15c-3.23.7-3.91-1.37-3.91-1.37-.53-1.34-1.29-1.7-1.29-1.7-1.05-.72.08-.7.08-.7 1.17.08 1.78 1.19 1.78 1.19 1.04 1.77 2.72 1.26 3.38.96.1-.75.4-1.26.74-1.55-2.58-.29-5.29-1.29-5.29-5.73 0-1.27.46-2.3 1.2-3.12-.12-.29-.52-1.47.12-3.07 0 0 .98-.31 3.2 1.19a11.2 11.2 0 0 1 5.82 0c2.22-1.5 3.19-1.19 3.19-1.19.64 1.6.24 2.78.12 3.07a4.5 4.5 0 0 1 1.2 3.12c0 4.46-2.72 5.44-5.3 5.73.42.36.79 1.07.79 2.16v3.22c0 .31.21.67.8.56A11.6 11.6 0 0 0 12 .7Z"
      />
    </svg>
  );
}

/** What the account looks like on GitHub. */
export function GitHubPicture({ picture }: { picture?: string }) {
  return (
    <span className="github-picture">
      {picture ? <img src={picture} alt="" /> : <GitHubMark />}
    </span>
  );
}
