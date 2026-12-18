# List available commands.
default:
    @just --list

# Build ./bin/silt.
build:
    go build -o bin/silt ./cmd/silt

# Build and install silt onto PATH (GOPATH/bin).
install: build
    go install ./cmd/silt

# Run the test suite.
test:
    go test ./...

# Run the synthetic-index benchmarks (SILT_BENCH_EVENTS=n to scale the corpus).
bench:
    scripts/bench.sh

# Run the test suite with a coverage profile and print the total.
coverage:
    scripts/coverage.sh

# Format check, vet, tests, and the CLI/MCP smoke test (what CI runs).
check:
    test -z "$(gofmt -l .)" || (gofmt -l . && false)
    go vet ./...
    go test -race ./...
    scripts/smoke.sh

# Install silt onto PATH and link the skill into ~/.agents/skills and ~/.claude/skills.
link:
    go install ./cmd/silt
    mkdir -p ~/.agents/skills ~/.claude/skills
    ln -sfn "{{justfile_directory()}}/skills/silt" ~/.agents/skills/silt
    ln -sfn "{{justfile_directory()}}/skills/silt" ~/.claude/skills/silt
    @echo "installed $(go env GOPATH)/bin/silt; linked ~/.agents/skills/silt, ~/.claude/skills/silt"

# Enable the repo's git hooks (conventional commit message check).
hooks:
    git config core.hooksPath .githooks
