PYTHON ?= python3.12
REQUIREMENTS := requirements.txt
ifeq ($(shell uname -s),Darwin)
REQUIREMENTS := requirements-macos.txt
endif

.PHONY: build native models test smoke server-init server

build:
	CGO_ENABLED=1 go build -o vindex .

native: build
	mkdir -p models media data
	test -x .venv/bin/python || $(PYTHON) -m venv .venv
	.venv/bin/python -m pip --version >/dev/null 2>&1 || .venv/bin/python -m ensurepip
	.venv/bin/python -m pip install --only-binary=:all: -r $(REQUIREMENTS)

models: build
	./vindex models

test:
	go test ./...
	go vet ./...

smoke: build
	.venv/bin/python tests/smoke.py

server-init:
	mkdir -p media data models
	@set -eu; if [ ! -e .env ]; then token=$$(openssl rand -hex 32); umask 077; printf 'VINDEX_TOKEN=%s\nVINDEX_UID=%s\nVINDEX_GID=%s\n' "$$token" "$$(id -u)" "$$(id -g)" > .env; fi

server: server-init
	docker compose build
	docker compose run --rm vindex models
	docker compose up -d --wait
