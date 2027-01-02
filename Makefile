.PHONY: check system contract race dev types fmt clean

check: ## What every pull request must pass.
	@sh dev/check.sh

system: ## All tests with the real programs.
	SYSTEM_TESTS=1 go test -count=1 ./test

contract: ## The provider adapters with their real programs and a scripted model.
	go test -count=1 -run ^TestProgramVersions$$ ./core/internal/provider -args -install "$(CURDIR)/.local/contract"
	npm ci --prefix core/internal/provider/claude/testdata/previous $(NPM_FLAGS)
	npm ci --prefix core/internal/provider/codex/testdata/previous $(NPM_FLAGS)
	go vet -tags live ./core/internal/provider/...
	PATH="$(CURDIR)/.local/contract/bin:$$PATH" TEST_CLAUDE_SDK="$(CURDIR)/.local/contract/claude" SYSTEM_TESTS=1 go test -count=1 -timeout 10m ./core/internal/provider/...

NPM_FLAGS = --include=optional --ignore-scripts --no-audit --no-fund

race:
	go test -race ./...

dev: ## Runs everything locally, without accounts, at http://127.0.0.1:5191.
	@sh dev/dev.sh

types: ## Writes the TypeScript types after a change in core/api.
	go run ./dev/types

fmt:
	gofmt -w core dev gateway host internal test

clean: ## Deletes the local development state.
	rm -rf .local web/dist
