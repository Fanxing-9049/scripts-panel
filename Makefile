BIN      := scripts-panel
GO       ?= go
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS  := -s -w
BUILD    := CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)"
DIST     := dist
ROOT     ?= /opt/scripts
PORT     ?= 8799

.PHONY: all build build-all run vet test install dist clean

all: build

## 本机构建
build:
	@mkdir -p bin
	$(BUILD) -o bin/$(BIN) ./cmd/scripts-panel
	@chmod 755 bin/$(BIN)

## 交叉编译（Linux amd64/arm64、macOS amd64/arm64；面板依赖 crontab/systemd，仅支持类 Unix）
build-all:
	@mkdir -p $(DIST)
	GOOS=linux   GOARCH=amd64 $(BUILD) -o $(DIST)/$(BIN)-linux-amd64 ./cmd/scripts-panel
	GOOS=linux   GOARCH=arm64 $(BUILD) -o $(DIST)/$(BIN)-linux-arm64 ./cmd/scripts-panel
	GOOS=darwin  GOARCH=amd64 $(BUILD) -o $(DIST)/$(BIN)-darwin-amd64 ./cmd/scripts-panel
	GOOS=darwin  GOARCH=arm64 $(BUILD) -o $(DIST)/$(BIN)-darwin-arm64 ./cmd/scripts-panel

## 本地试跑（用 .run/ 空目录，不写系统目录）
run: build
	@mkdir -p .run/jobs .run/logs .run/trash .run/backups .run/templates
	@cp -f templates/* .run/templates/
	@printf '{\n "title": "脚本管理面板",\n "port": $(PORT),\n "scripts_dir": "%s/.run",\n "backup_dir": "%s/.run/backups",\n "items": []\n}\n' "$(CURDIR)" "$(CURDIR)" > .run/panel.json
	./bin/$(BIN) -config .run/panel.json

vet:
	CGO_ENABLED=0 $(GO) vet ./...

test:
	CGO_ENABLED=0 $(GO) test ./...

## 打包源码（git archive，只含受版本控制文件）
dist:
	@mkdir -p $(DIST)
	git archive --format=tar.gz --prefix=scripts-panel-$(VERSION)/ -o $(DIST)/scripts-panel-$(VERSION)-src.tar.gz HEAD

## 安装（默认 /opt/scripts，需 root；可覆盖 ROOT=/path PORT=8799 SP_NO_SERVICE=1）
install: build
	SP_ROOT="$(ROOT)" SP_PORT="$(PORT)" ./install.sh

clean:
	rm -rf bin $(DIST)
