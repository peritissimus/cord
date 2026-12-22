#!/bin/sh
# Rebuild the small Android helper embedded in cordd. Normal builds use
# the checked-in dex so they do not need Java or the Android SDK.
set -eu
cd "$(dirname "$0")/.."
sdk=${ANDROID_HOME:-"$HOME/Library/Android/sdk"}
jar="$sdk/platforms/android-34/android.jar"
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
javac -g:none --release 8 -classpath "$jar" -d "$out" daemon/android/CordField.java daemon/android/CordEditor.java daemon/android/CordUI.java daemon/android/CordSwipe.java
"$sdk/build-tools/34.0.0/d8" --release --min-api 30 --lib "$jar" --output "$out" "$out"/Cord*.class
cp "$out/classes.dex" daemon/android/field.dex
