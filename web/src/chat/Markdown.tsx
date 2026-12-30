import { memo } from "react";
import Markdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";

const remarkPlugins = [remarkGfm];

// Links are deliberate navigation. Don't fetch remote media or embed HTML
// just because a tool or a model included it in a reply.
const components: Components = {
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
};

export default memo(function Reply({ text }: { text: string }) {
  return (
    <Markdown skipHtml remarkPlugins={remarkPlugins} components={components}>
      {text}
    </Markdown>
  );
});
