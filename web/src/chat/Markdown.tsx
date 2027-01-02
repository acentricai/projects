import { createContext, memo, useContext, type ReactNode } from "react";
import Markdown, { defaultUrlTransform, type Components } from "react-markdown";
import remarkGfm from "remark-gfm";
import { useLive } from "../api/useLive.ts";
import { navigate, pathOf } from "../app/route.ts";
import { memberList } from "./members.ts";

const remarkPlugins = [remarkGfm];

const memberLink = /^member:(mb-[a-z0-9]+)$/;

/** Keeps links to web pages, mail and members. Any other kind becomes plain text. */
function urlTransform(url: string, key: string) {
  if (key === "href" && memberLink.test(url)) return url;
  return /^(ircs?|xmpp):/i.test(url) ? "" : defaultUrlTransform(url);
}

const Project = createContext("");

/** Opens the conversation with a member, in this tab. Without such a member it is only text. */
function MemberLink({ id, children }: { id: string; children: ReactNode }) {
  const project = useContext(Project);
  const { value: members } = useLive(memberList(project));
  const member = members?.find((member) => member.id === id);
  if (!member) return <>{children}</>;
  const route = member.role === "manager" ? ({ at: "manager" } as const) : ({ at: "member", project, member: id } as const);
  return (
    <a
      href={pathOf(route)}
      onClick={(e) => {
        if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return; // The browser opens another tab or window.
        e.preventDefault();
        navigate(route);
      }}
    >
      {children}
    </a>
  );
}

// Links are deliberate navigation. Don't fetch remote media or embed HTML
// just because a tool or a model included it in a reply.
const components: Components = {
  a: ({ href, children }) => {
    const member = href && memberLink.exec(href)?.[1];
    if (member) return <MemberLink id={member}>{children}</MemberLink>;
    return href ? (
      <a href={href} rel="noreferrer" target="_blank">
        {children}
      </a>
    ) : (
      <>{children}</>
    );
  },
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

export default memo(function Reply({ text, project }: { text: string; project: string }) {
  return (
    <Project value={project}>
      <Markdown skipHtml remarkPlugins={remarkPlugins} components={components} urlTransform={urlTransform}>
        {text}
      </Markdown>
    </Project>
  );
});
