package loop

import (
	"html"
	"regexp"
	"strings"

	"github.com/acentricai/projects/core/internal/team"
)

// Keep Markdown, code and links. Only Core can write a tag that has a meaning,
// even if a sender quotes an earlier prompt or the output of a tool.
var reservedTag = regexp.MustCompile(`(?i)<\s*/?\s*(message|reply_to|attachments|trigger|notices|bash|system)\b`)

func escape(body string) string {
	return reservedTag.ReplaceAllStringFunc(body, func(tag string) string { return "&lt;" + tag[1:] })
}

func attr(name, value string) string {
	if value == "" {
		return ""
	}
	return " " + name + `="` + html.EscapeString(value) + `"`
}

// render returns an input as the model sees it.
func render(in Input) string {
	at := attr("time", in.At.UTC().Format("2006-01-02 15:04 UTC"))
	body := escape(in.Text)
	switch in.Kind {
	case KindBash:
		meta := attr("ref", in.Bash.Ref) + attr("exit", in.Bash.Exit) + attr("status", in.Bash.Status) + attr("duration", in.Bash.Duration)
		return "<notices" + at + ">\n<bash" + meta + ">\n" + body + "\n</bash>\n</notices>"
	case KindSystem:
		return "<system" + at + ">\n" + body + "\n</system>"
	}
	var b strings.Builder
	note := ""
	if in.From == string(team.Human) {
		// Beside the message, because some models forget the instructions by then. It does
		// not ask for a reply, or others would send empty ones.
		note = "Only send_message reaches them, not your final response."
	}
	b.WriteString("<message" + attr("from", in.From) + attr("name", in.Name) + attr("id", in.Ref) + at + attr("note", note) + ">\n")
	if r := in.Reply; r != nil {
		b.WriteString("<reply_to" + attr("id", r.Ref) + attr("from", r.From) + ">\n" + escape(r.Excerpt) + "\n</reply_to>\n\n")
	}
	b.WriteString(body)
	if t := in.Trigger; t != nil {
		b.WriteString("\n\n<trigger" + attr("type", t.Type) + attr("run", t.Run) + ">")
		if len(t.Data) > 0 {
			b.WriteString("\n" + escape(string(t.Data)) + "\n")
		}
		b.WriteString("</trigger>")
	}
	if len(in.Attachments) > 0 {
		b.WriteString("\n\n<attachments>")
		for _, path := range in.Attachments {
			b.WriteString("\n- " + escape(path))
		}
		b.WriteString("\n</attachments>")
	}
	b.WriteString("\n</message>")
	return b.String()
}
