#!/bin/bash
# Tests the Mac app's code that needs no window.
set -euo pipefail
cd "$(dirname "$0")/.."
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
swiftc -swift-version 5 -suppress-warnings -o "$T/test" mac/Tests/main.swift mac/Sources/DroidDrop/{AppDelegate,Engine,Files,Model,Link,Theme,Views,Sheets}.swift
"$T/test"
echo "All passed."
