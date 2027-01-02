#!/bin/bash
# Checks this package: comments, types, lints, tests and the build.
set -e
cd "$(dirname "$0")"

command -v blood >/dev/null 2>&1 || {
	echo "Error: blood is not on PATH. See https://blood-lang.org" >&2
	exit 1
}

echo "Checking comments..."
bash ../comment-check.sh

# --frozen refuses a package.lock that is out of date.
echo "Checking types and ownership..."
blood check --frozen

echo "Linting..."
blood lint --dead --entry nib.main --frozen

echo "Testing for memory errors..."
blood test --asan --frozen

echo "Testing for data races..."
blood test --tsan --frozen

echo "Building..."
mkdir -p bin
blood build nib.main --frozen -o bin/nib-blood

echo "✓ All Blood checks passed"
