.PHONY: build test clean arm64 amd64 mac

BINARY := pdf2epub

build:
	go build -trimpath -ldflags="-s -w" -o $(BINARY) ./cmd/pdf2epub

test:
	go test -v ./...

arm64:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o $(BINARY)-linux-arm64 ./cmd/pdf2epub

amd64:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o $(BINARY)-linux-amd64 ./cmd/pdf2epub

mac:
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o $(BINARY)-darwin-arm64 ./cmd/pdf2epub

clean:
	rm -f $(BINARY) $(BINARY)-*
