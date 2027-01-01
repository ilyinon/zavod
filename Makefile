LISTEN ?= 127.0.0.1:8787
DATA_DIR ?=
export LISTEN DATA_DIR

data_flag = $(if $(strip $(DATA_DIR)),--data-dir "$$DATA_DIR")

.PHONY: help deps web-build build run open test test-e2e

help:
	@printf '%s\n' \
		'make run       Запустить контроллер в терминале (по умолчанию 127.0.0.1:8787)' \
		'make open      Открыть дашборд в браузере' \
		'make build     Собрать frontend и bin/reviewloop' \
		'make deps      Установить зависимости frontend' \
		'make test      Запустить тесты Go и frontend' \
		'make test-e2e  Запустить браузерные тесты'

deps:
	pnpm --dir web install --frozen-lockfile

web-build: deps
	pnpm --dir web build

build: web-build
	go build -o bin/reviewloop ./cmd/reviewloop

bin/reviewloop:
	$(MAKE) build

run: bin/reviewloop
	./bin/reviewloop serve --listen "$$LISTEN" $(data_flag)

open: bin/reviewloop
	./bin/reviewloop dashboard $(data_flag)

test: web-build
	go test ./...
	pnpm --dir web test --run

test-e2e: web-build
	mkdir -p bin
	pnpm --dir web test:e2e
