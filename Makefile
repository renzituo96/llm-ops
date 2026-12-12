APP_NAME := llm-guard
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
LDFLAGS  := -s -w -X main.version=$(VERSION)
COMPOSE  := docker compose -f deploy/docker-compose.yml

.PHONY: help build test vet fmt docker-build up down status logs discover clean

help:
	@echo "LLM-Ops 常用命令:"
	@echo "  make build        编译 llm-guard 静态二进制 (零外部依赖)"
	@echo "  make test         运行单元测试"
	@echo "  make vet          执行 go vet 静态检查"
	@echo "  make docker-build 构建轻量 Docker 镜像"
	@echo "  make up           启动整套监控与自愈平台"
	@echo "  make down         停止平台"
	@echo "  make discover     自动扫描本机运行的大模型服务（含自定义端口）"
	@echo "  make clean        清理构建产物"

build:
	mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(APP_NAME) ./cmd/llm-guard

test:
	go test -v -race ./...

vet:
	go vet ./...

fmt:
	gofmt -s -w cmd internal

docker-build:
	docker build --build-arg VERSION=$(VERSION) -t llm-ops/llm-guard:$(VERSION) .

up:
	$(COMPOSE) up -d

down:
	$(COMPOSE) down

status:
	$(COMPOSE) ps

logs:
	$(COMPOSE) logs -f --tail=100

discover: build
	./bin/$(APP_NAME) discover

clean:
	rm -rf bin dist coverage.txt
