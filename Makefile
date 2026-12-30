.PHONY: check system race dev types fmt clean

check: ## What every pull request must pass.
	@sh dev/check.sh

system: ## All tests with the real programs.
	SYSTEM_TESTS=1 go test -count=1 ./test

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
