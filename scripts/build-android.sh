#!/bin/bash
# Builds a signed dist/DroidDrop-android-VERSION.apk. The signing key is read
# from ~/.droiddrop-signing/keystore.properties. Needs JDK 17 and the Android SDK.
set -euo pipefail
cd "$(dirname "$0")/../android"
VERSION=$(sed -n 's/.*versionName = "\(.*\)"/\1/p' app/build.gradle.kts)
export JAVA_HOME=${JAVA_HOME:-/opt/homebrew/opt/openjdk@17}
export ANDROID_HOME=${ANDROID_HOME:-/opt/homebrew/share/android-commandlinetools}
./gradlew --console=plain :core:test :app:lintRelease :app:assembleRelease
mkdir -p ../dist
"$ANDROID_HOME"/build-tools/35.0.1/apksigner verify --print-certs app/build/outputs/apk/release/app-release.apk
cp app/build/outputs/apk/release/app-release.apk "../dist/DroidDrop-android-$VERSION.apk"
echo "Built dist/DroidDrop-android-$VERSION.apk"
