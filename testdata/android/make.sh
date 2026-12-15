#!/usr/bin/env bash
# Builds sample.apk + split_config.arm64_v8a.apk for the P5 test (javac + d8 from the
# Android SDK; no app framework needed). Run from this folder; commit the outputs.
set -euo pipefail
SDK="${ANDROID_HOME:-$LOCALAPPDATA/Android/Sdk}"
D8JAR="$(ls -d "$SDK"/build-tools/*/ | sort -V | tail -1)lib/d8.jar"
JAR="$(ls -d "$SDK"/platforms/android-*/ | sort -V | tail -1)android.jar"
rm -rf build && mkdir -p build/classes build/dex build/apk/assets/www build/split/assets
javac -d build/classes --release 11 -cp "$JAR" $(find src -name '*.java')
java -cp "$D8JAR" com.android.tools.r8.D8 --output build/dex --lib "$JAR" $(find build/classes -name '*.class')
cp build/dex/classes.dex build/apk/
printf '%s' 'fetch("/api/rn/profile",{method:"PUT"});const u="https://api.acme-mobile.com/v3/feed";' > build/apk/assets/index.android.bundle
printf '%s' '<html><script>fetch("/api/cordova/notes")</script></html>' > build/apk/assets/www/index.html
printf '\xc6\x1f\xbc\x03\xc1\x03\x19\x1fHERMES' > build/split/assets/hermes.bundle
# APK entry names use "/" (PowerShell's Compress-Archive writes "\\").
zipdir() { python -I -c 'import sys,os,zipfile
z=zipfile.ZipFile(sys.argv[2],"w",zipfile.ZIP_DEFLATED)
for r,_,fs in os.walk(sys.argv[1]):
  for f in fs:
    p=os.path.join(r,f); z.write(p,os.path.relpath(p,sys.argv[1]).replace(os.sep,"/"))
z.close()' "$1" "$2"; }
zipdir build/apk sample.apk
zipdir build/split split_config.arm64_v8a.apk
rm -rf build
