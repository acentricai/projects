# messages

Step 3. Attachments, history, read marks, model change on send. The rules in [README](README.md) apply.

The types and routes for the web client are in `core/api` already. Two things about their handlers:

- An upload can take longer than the 15 seconds that `core/internal/api/server.go` allows for reading a request. Give that handler its own read deadline. In the old system large uploads broke off here.
- A message that was sent, and a read mark, `Touch` the member. Screens read the conversation again only then.

## Paths

- `core/internal/messages/`
- `core/api/messages.go`
- `core/api/attachments.go`
- `core/internal/api/messages*.go`
- `core/internal/api/attachments*.go`
- `core/internal/workflows/send*.go`
- `core/internal/tools/message*.go`

## Inventory

CLI-17 to 20, RUN-20 to 25, RUN-27 to 34, VM-53 to 54, HTTP-31, HTTP-65 to 72.

## Done

- The inventory entries above work, and their old tests are carried over or listed as dropped with the reason.
- A lost reply after uploads were consumed returns the first message; an attachment waits for a sleeping Machine.
