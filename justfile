default: test

build:
    go build -o bin/silt ./cmd/silt

test:
    go vet ./...
    go test ./...

install:
    go install ./cmd/silt
