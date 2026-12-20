VERSION ?= 0.23.0
LDFLAGS := -s -w
RELFLAGS := -X main.BuildKind=release -X github.com/vyrion-network/vyrion-node/internal/node.Version=$(VERSION)
PLATFORMS := linux/amd64 linux/arm64 darwin/arm64 darwin/amd64 windows/amd64

.PHONY: build test e2e release clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/ ./cmd/...

test:
	go vet ./...
	go test ./...

e2e:
	./contrib/e2e-local.sh

# Reproducible release binaries + SHA256SUMS. (Linux vyriond links glibc
# dynamically so the GPU miner can load OpenCL; everything else is static.)
# The standalone GPU miner (vyrion-gpuminer) ships for Linux and Windows.
release: clean
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; ext=; [ $$os = windows ] && ext=.exe; \
		out=dist/vyrion-$(VERSION)-$$os-$$arch; mkdir -p $$out; \
		echo "building $$out"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS) $(RELFLAGS)" -o $$out/vyriond$$ext ./cmd/vyriond || exit 1; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS) $(RELFLAGS)" -o $$out/vyrion-cli$$ext ./cmd/vyrion-cli || exit 1; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o $$out/vyrion-release$$ext ./cmd/vyrion-release || exit 1; \
		if [ $$os = linux ] || [ $$os = windows ]; then \
			CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o $$out/vyrion-gpuminer$$ext ./cmd/vyrion-gpuminer || exit 1; \
		fi; \
		cp contrib/vyrion.conf.example contrib/THIRD_PARTY_NOTICES.txt LICENSE ../CHANGELOG.md $$out/; \
		if [ $$os = linux ]; then cp contrib/systemd/vyriond.service $$out/; fi; \
		if [ $$os = windows ]; then \
			CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS) $(RELFLAGS) -H=windowsgui" -o $$out/vyriond-bg.exe ./cmd/vyriond || exit 1; \
			cp contrib/windows/* $$out/; \
			(cd dist && zip -qr vyrion-$(VERSION)-$$os-$$arch.zip vyrion-$(VERSION)-$$os-$$arch); \
		else \
			(cd dist && tar czf vyrion-$(VERSION)-$$os-$$arch.tar.gz vyrion-$(VERSION)-$$os-$$arch); \
		fi; \
	done
	cd dist && sha256sum *.tar.gz *.zip > SHA256SUMS

clean:
	rm -rf bin dist
