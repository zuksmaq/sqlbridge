#!/usr/bin/env bash
# Everything CI runs, in the order CI runs it, so a local pass and a CI pass
# cannot disagree: CI runs this file.
#
#   verify.sh              gofmt, vet, and the default suite, with no container
#                          runtime reachable
#   verify.sh integration  the integration-tagged suite, which needs one
set -euo pipefail

cd "$(dirname "$0")/.."

case "${1:-default}" in
default)
	echo "==> gofmt"
	unformatted="$(gofmt -l .)"
	if [ -n "$unformatted" ]; then
		printf 'not gofmt-clean:\n%s\n' "$unformatted" >&2
		exit 1
	fi

	echo "==> go vet"
	go vet ./...

	# DOCKER_HOST points at nothing on purpose, so a reach for a container
	# fails here rather than in a consumer's checkout.
	echo "==> go test"
	DOCKER_HOST=unix:///nonexistent/sqlbridge-no-container.sock \
		go test -race -count=1 ./...
	;;
integration)
	# Longer than go test's own 10 minute default, because starting the engines
	# is most of the wall clock here.
	#
	# One package at a time: go test would otherwise run the engines' suites
	# concurrently, and two database containers starting at once are slow enough
	# to miss their own readiness deadlines on a machine of any modest size.
	echo "==> go test -tags integration"
	go test -race -count=1 -p 1 -tags integration -timeout 20m ./...
	;;
*)
	echo "usage: verify.sh [default|integration]" >&2
	exit 2
	;;
esac
