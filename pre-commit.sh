#!/bin/bash
set -e

# Formatting is checked, not rewritten.
echo "Checking formatting..."
make fmt-check

echo "Checking comments..."
make comment-check

echo "Checking module files..."
make mod-tidy-check

echo "Vetting..."
make vet

echo "Linting..."
make lint

echo "✓ All checks passed"
