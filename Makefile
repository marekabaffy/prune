# Builds prune from this checkout into ~/.local/bin (override with PREFIX=...).
PREFIX ?= $(HOME)/.local

.PHONY: install
install:
	go build -o $(PREFIX)/bin/prune ./cmd/prune
