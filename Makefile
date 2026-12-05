BINARY := lazyzfs
BIN_DIR := bin
PKG := ./cmd/lazyzfs
LDFLAGS := -s -w

# TrueNAS 部署配置（可通过命令行覆盖：make deploy HOST=admin@truenas）
HOST ?= truenas
REMOTE_DIR ?= ~/.local/bin
GOOS_TARGET ?= linux
GOARCH_TARGET ?= amd64

.PHONY: all build build-truenas build-freebsd test clean deploy

all: build

build:
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 go build -ldflags="$(LDFLAGS)" -o $(BIN_DIR)/$(BINARY) $(PKG)
	@echo "Built $(BIN_DIR)/$(BINARY)"

# 静态编译 TrueNAS SCALE (Linux amd64) 单二进制，零外部库依赖
build-truenas:
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 GOOS=$(GOOS_TARGET) GOARCH=$(GOARCH_TARGET) go build -ldflags="$(LDFLAGS)" -o $(BIN_DIR)/$(BINARY)-$(GOOS_TARGET)-$(GOARCH_TARGET) $(PKG)
	@echo "Built $(BIN_DIR)/$(BINARY)-$(GOOS_TARGET)-$(GOARCH_TARGET)"

# 静态编译 TrueNAS CORE (FreeBSD amd64) 单二进制
build-freebsd:
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 GOOS=freebsd GOARCH=amd64 go build -ldflags="$(LDFLAGS)" -o $(BIN_DIR)/$(BINARY)-freebsd-amd64 $(PKG)
	@echo "Built $(BIN_DIR)/$(BINARY)-freebsd-amd64"

# 编译并一键同步到 TrueNAS（支持 rsync 或 scp）
deploy: build-truenas
	ssh $(HOST) "mkdir -p $(REMOTE_DIR)"
	rsync -avz --progress $(BIN_DIR)/$(BINARY)-$(GOOS_TARGET)-$(GOARCH_TARGET) $(HOST):$(REMOTE_DIR)/$(BINARY)
	ssh $(HOST) "chmod +x $(REMOTE_DIR)/$(BINARY)"
	@echo "Deployed to $(HOST):$(REMOTE_DIR)/$(BINARY)"

test:
	go test -v -race ./...

clean:
	rm -rf $(BIN_DIR)
