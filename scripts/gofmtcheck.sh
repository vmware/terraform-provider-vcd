#!/usr/bin/env bash

# Check gofmt
echo "==> Checking that code complies with gofmt requirements..."
# Use the gofmt of the toolchain selected by go.mod, as gofmt output can differ between Go versions
goroot=$(go env GOROOT) || { echo "unable to determine GOROOT with 'go env GOROOT'"; exit 1; }
gofmt="$goroot/bin/gofmt"
if [[ ! -x "$gofmt" ]]; then
    echo "gofmt not found at $gofmt"
    exit 1
fi
gofmt_files=$("$gofmt" -s -l $(find . -name '*.go' | grep -v vendor)) || { echo "gofmt failed"; exit 1; }
if [[ -n ${gofmt_files} ]]; then
    echo 'gofmt needs running on the following files:'
    echo "${gofmt_files}"
    echo "You can use the command: \`make fmt\` to reformat code."
    exit 1
fi

exit 0
