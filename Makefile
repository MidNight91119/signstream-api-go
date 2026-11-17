.PHONY: build run test race lint docker parity clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/signstream-api ./cmd/api

run:
	go run ./cmd/api

test:
	go test ./...

race:
	go test -race -count=1 ./...

lint:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && echo "run gofmt -w ." && exit 1)
	go vet ./...

docker:
	docker build -t signstream-api .

# Side-by-side check against the original TypeScript API. Needs bun and a checkout of the
# original repo: make parity ORIGINAL=../avatar-sign
parity: build
	scripts/parity/compare.sh $(ORIGINAL)
	python3 scripts/parity/diff.py scripts/parity/out

clean:
	rm -rf bin scripts/parity/out
