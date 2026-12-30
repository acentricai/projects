import Markdown from "react-markdown";
import remarkGfm from "remark-gfm";

// Links are deliberate navigation. Don't fetch remote media or embed HTML
// just because a tool or a model included it in a reply.
export default function Reply({ text }: { text: string }) {
  return (
    <Markdown
      skipHtml
      remarkPlugins={[remarkGfm]}
      components={{
        a: ({ href, children }) =>
          href ? (
            <a href={href} rel="noreferrer" target="_blank">
              {children}
            </a>
          ) : (
            <>{children}</>
          ),
        img: ({ alt, src }) =>
          src ? (
            <a href={src} rel="noreferrer" target="_blank">
              {alt || "Image"}
            </a>
          ) : (
            <>{alt}</>
          ),
        table: ({ children }) => (
          <div className="message-table">
            <table>{children}</table>
          </div>
        ),
      }}
    >
      {text}
    </Markdown>
  );
}
