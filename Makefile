BIN      := scripts-panel
GO       ?= go
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS  := -s -w
BUILD    := CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)"
DIST     := dist

.PHONY: all build build-all run vet test install dist clean

all: build

## 本机构建
build:
	@mkdir -p bin
	$(BUILD) -o bin/$(BIN) ./cmd/scripts-panel

## 交叉编译（Linux amd64/arm64、macOS amd64/arm64；面板依赖 crontab/systemd，仅支持类 Unix）
build-all:
	@mkdir -p $(DIST)
	GOOS=linux   GOARCH=amd64 $(BUILD) -o $(DIST)/$(BIN)-linux-amd64 ./cmd/scripts-panel
	GOOS=linux   GOARCH=arm64 $(BUILD) -o $(DIST)/$(BIN)-linux-arm64 ./cmd/scripts-panel
	GOOS=darwin  GOARCH=amd64 $(BUILD) -o $(DIST)/$(BIN)-darwin-amd64 ./cmd/scripts-panel
	GOOS=darwin  GOARCH=arm64 $(BUILD) -o $(DIST)/$(BIN)-darwin-arm64 ./cmd/scripts-panel

## 本地试跑（用示例配置，端口 8799，数据目录 /vol1/scripts）
run: build
	./bin/$(BIN) -config examples/panel.json

vet:
	CGO_ENABLED=0 $(GO) vet ./...

test:
	CGO_ENABLED=0 $(GO) test ./...

## 打包源码（git archive，只含受版本控制文件）
dist:
	@mkdir -p $(DIST)
	git archive --format=tar.gz --prefix=scripts-panel-$(VERSION)/ -o $(DIST)/scripts-panel-$(VERSION)-src.tar.gz HEAD

## 安装到 /vol1/scripts（需 root）
install: build
	install -d /vol1/scripts/bin /vol1/scripts/jobs /vol1/scripts/logs /vol1/scripts/trash /vol1/scripts/backups /vol1/scripts/templates
	install -m 755 bin/$(BIN) /vol1/scripts/bin/$(BIN)
	cp -f templates/* /vol1/scripts/templates/
	@test -f /vol1/scripts/panel.json || cp examples/panel.json /vol1/scripts/panel.json
	install -m 644 deploy/scripts-panel.service /etc/systemd/system/scripts-panel.service
	install -m 644 deploy/panel-alert@.service /etc/systemd/system/panel-alert@.service
	systemctl daemon-reload
	systemctl enable --now scripts-panel

clean:
	rm -rf bin $(DIST)
