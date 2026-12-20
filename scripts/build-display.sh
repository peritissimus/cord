#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
sdk=${ANDROID_HOME:-"$HOME/Library/Android/sdk"}
jar="$sdk/platforms/android-34/android.jar"
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
javac -g:none --release 8 -classpath "$jar" -d "$out" daemon/android/CordDisplay.java
"$sdk/build-tools/34.0.0/d8" --release --min-api 30 --lib "$jar" --output "$out" "$out/CordDisplay.class"
cp "$out/classes.dex" daemon/android/display.dex
