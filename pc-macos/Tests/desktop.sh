#!/bin/bash
# Run only on a fresh CI Mac. Launch the native application first, then run
# instrumented assertions in a separate disposable bundle with the same assets.
set -euo pipefail
cd "$(dirname "$0")/.."
app=$1
xcrun swiftc -parse-as-library -swift-version 5 -target "$(uname -m)-apple-macosx13.0" \
  Sources/Notifications.swift Tests/NotificationTests.swift -o "$RUNNER_TEMP/notification-tests"
"$RUNNER_TEMP/notification-tests"
probe="$RUNNER_TEMP/DesktopSmoke.app"
cp -R "$app" "$probe"
sources=()
for src in Sources/*.swift; do
  if [[ $src != Sources/main.swift ]]; then sources+=("$src"); fi
done
xcrun swiftc -parse-as-library -swift-version 5 -target "$(uname -m)-apple-macosx13.0" \
  "${sources[@]}" Tests/QuickSendTests.swift -o "$RUNNER_TEMP/quick-send-tests"
"$RUNNER_TEMP/quick-send-tests"
xcrun swiftc -parse-as-library -swift-version 5 -target "$(uname -m)-apple-macosx13.0" \
  "${sources[@]}" Tests/DropCheckTests.swift -o "$RUNNER_TEMP/drop-check-tests"
"$RUNNER_TEMP/drop-check-tests"
bin="$probe/Contents/MacOS/AirClip"
xcrun swiftc -O -parse-as-library -swift-version 5 -target "$(uname -m)-apple-macosx13.0" \
  "${sources[@]}" Tests/DesktopSmoke.swift -o "$bin"
codesign --force --sign - --timestamp=none "$probe"
"$app/Contents/MacOS/AirClip" &
pid=$!
trap 'kill "$pid" 2>/dev/null || true' EXIT
for i in {1..30}; do
  kill -0 "$pid"
  if "$bin" "$pid"; then break; fi
  sleep 1
done
"$bin" "$pid"
# A single sample, not a memory budget. Include the helper separately.
ps -o pid=,rss=,pcpu=,comm= -p "$pid"
helper=$(pgrep -P "$pid" -x airclip-core)
ps -o pid=,rss=,pcpu=,comm= -p "$helper"
# Direct second launches must leave the original process and its helper intact.
"$app/Contents/MacOS/AirClip" &
second=$!
for i in {1..10}; do
  if ! kill -0 "$second" 2>/dev/null; then break; fi
  sleep 1
done
if kill -0 "$second" 2>/dev/null; then
  kill "$second"
  echo 'Unexpected second app instance'
  exit 1
fi
wait "$second"
kill -0 "$pid"
kill -0 "$helper"
echo 'Verified single instance'
kill "$pid"
wait "$pid" || test $? -eq 143
trap - EXIT
for i in {1..10}; do
  if ! kill -0 "$helper" 2>/dev/null; then break; fi
  sleep 1
done
if kill -0 "$helper" 2>/dev/null; then echo 'Orphaned helper'; exit 1; fi
"$bin"
echo 'Verified instrumented app exit'
