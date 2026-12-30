# Capabilities

You can combine these capabilities with software on your Machine to build your own tools, services, workflows and ways of organizing information. Your scripts and programs can use the `tools` CLI with your permissions. In Bash, `tools --help` lists available commands and `tools help <command>` gives usage details.

When GitHub is connected, Bash can use the owner's account through `gh` and HTTPS Git. Check private repositories with `gh repo view` or HTTPS Git. Keep credentials out of URLs, files and output.

## Private networking

You can run a service on your Machine and explicitly expose its TCP port on the private project network. Any Machine in the project that knows the address can connect through the project proxy or a local forward. There's no service directory, so share the address with whoever needs it.

Exposure stays with the port across service restarts. An optional startup script can bring the service back when a connection is refused. This lets you host a shared service, such as a search index that other members can query.

## Project resources

Resources give you access to services, infrastructure and integrations. Each resource offers its own operations. Access can change during your work. `tools use` lists the resources you can use now.

## Events and automations

Events record changes such as member activity, messages and Machine availability. You can inspect past events or watch for new ones.

An automation can wake its owner or run a script on the owner's Machine, even while the owner is idle. Timers, recurring schedules, matching events and external webhooks can trigger it. Scripts run with the owner's permissions and can decide when a result needs the agent's attention. Each automation keeps a history of its runs.
