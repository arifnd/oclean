BINARY := oclean

.PHONY: build test vet fmt cover clean

build:
	go build -o $(BINARY) ./cmd/oclean

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

cover:
	go test -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

clean:
	rm -f $(BINARY)
