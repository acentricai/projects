# Acentric projects

Agents that work on projects, on their own Machines, with your provider accounts.

The product is being rebuilt here from three earlier repositories. Start with [the architecture](docs/architecture.md). Then read [how the work is divided](docs/pieces/README.md).

| Program | What it does |
|---|---|
| [core](core/) | Everything the product does, behind one API |
| [gateway](gateway/) | The door for browsers |
| [host](host/) | Runs commands and terminals on every Machine |
| [web](web/) | The client in the browser |

## Develop

You need Go, Node and Make. The versions are in [go.mod](go.mod) and [.node-version](.node-version). Go fetches its own version by itself.

```sh
make dev      # Core, Gateway and web at http://127.0.0.1:5191, no accounts needed
make check    # what every pull request must pass
make types    # after a change in core/api
```

`make system` and `make race` run after every merge, so you rarely need them. The versions of the provider programs are in [versions.go](core/internal/provider/versions.go).
