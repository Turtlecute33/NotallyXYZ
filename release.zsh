#!/bin/zsh
# Builds the release files into dist/, with SHA256SUMS. Android and the other platforms have
# separate releases and numbers.
#   ./release.zsh android   Signed Android APK into dist/android-<name>/, where <name> is
#                           app.versionName in android/gradle.properties. The release tag is
#                           android-<name>: app updaters compare the tag with the version name.
#   ./release.zsh 1.2.0     macOS disk image (universal) into dist/1.2.0/. The release tag is
#                           v1.2.0. When the tag is pushed, GitHub Actions builds the server image
#                           and the Linux and Windows apps, and adds the desktop files to
#                           SHA256SUMS of the release.
set -euo pipefail
version=${1:?usage: ./release.zsh android | <version>}
root=${0:A:h}
[[ -z $(git -C $root status --porcelain) ]] || { print -u2 "The git tree has changes. Commit or stash them first."; exit 1 }

if [[ $version == android ]]; then
  name=$(sed -n 's/^app\.versionName=//p' $root/android/gradle.properties)
  out=$root/dist/android-$name
  rm -rf $out && mkdir -p $out
  print "== Android $name"
  $root/android/scripts/build-release.zsh
  cp $root/android/app/build/outputs/apk/release/NotallyXYZ-$name.apk $out/NotallyXYZ-android-$name.apk
else
  [[ $version =~ '^[0-9]+\.[0-9]+\.[0-9]+$' ]] || { print -u2 "The version must be like 1.2.3."; exit 2 }
  plist=$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' $root/mac/Resources/Info.plist)
  [[ $plist == $version ]] || { print -u2 "mac/Resources/Info.plist has version $plist, not $version."; exit 2 }
  out=$root/dist/$version
  rm -rf $out && mkdir -p $out
  print "== macOS"
  (cd $root/mac && UNIVERSAL=1 SIGNED=1 ./build-app.sh)
  $root/mac/make-dmg.zsh $out/NotallyXYZ-macos-$version.dmg
fi

(cd $out && shasum -a 256 * > SHA256SUMS && cat SHA256SUMS)
