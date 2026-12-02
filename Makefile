.PHONY: build test test-docker lint schema guide help

build: ## Build bin/proteus
	go build -o bin/proteus ./cmd/proteus

test: ## Run unit tests
	go test ./...

test-docker: ## Run tests that need Docker
	go test -tags docker ./test/...

lint: ## Check formatting and run go vet
	gofmt -l . | tee /dev/stderr | (! read)
	go vet ./...

schema: ## Copy the canonical JSON Schema to its embedded copy
	cp schema/proteus.stack.schema.json internal/schema/proteus.stack.schema.json

guide: ## Sync the agent guide (docs/agents.md) to its embedded copy and the skill
	cp docs/agents.md internal/cli/guide/agents.md
	{ sed -n 1,5p skills/proteus-stack/SKILL.md; cat docs/agents.md; } > skills/proteus-stack/SKILL.md.tmp
	mv skills/proteus-stack/SKILL.md.tmp skills/proteus-stack/SKILL.md

help: ## List targets
	@grep -E '^[a-zA-Z0-9_-]+:.*##' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "%-12s %s\n", $$1, $$2}'
