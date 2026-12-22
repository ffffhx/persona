#!/usr/bin/env bash
# Deterministic Android chat-area anti-jump / scroll-stability gate.
# Comparable to the Web anti-jump E2E gate (web/e2e/chat-send-unpinned-no-scroll.mjs).
#
# Usage:
#   scripts/check-android-anti-jump.sh [--max-workers N] [--all-chat] [--help]
#
# Runs headless Robolectric + Jetpack Compose UI tests across:
#   - :core:chatlist (ChatListAntiJumpGateTest, ChatListFollowFrameTest, ChatListFrozenRevealTest,
#                     ChatListStateTest, ChatListTest)
#   - :feature:chat  (ChatAntiJumpGateTest, ChatBottomOverscrollTest, FoldHeaderAnchorTest,
#                     StreamingReaderFramesTest, ChatScrollRecompositionTest)
#
# Optional on-device scroll-jank capture when a phone/emulator is connected over ADB:
#   python3 scripts/diag/android_scroll_perf.py --serial <adb-serial>
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
MAX_WORKERS="${ANDROID_MAX_WORKERS:-4}"
ALL_CHAT=0

usage() {
  awk 'NR==1 {next} /^#/ {sub(/^# ?/, ""); print; next} {exit}' "$0"
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --max-workers)
      MAX_WORKERS="${2:?--max-workers requires a number}"
      shift 2
      ;;
    --all-chat)
      ALL_CHAT=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Unknown option: $1 (see --help)" >&2
      exit 2
      ;;
  esac
done

# Resolve JDK 21 if JAVA_HOME is unset or points to an older JVM.
java_major() {
  local bin="$1"
  [ -x "$bin" ] || return 1
  "$bin" -version 2>&1 | head -n 1 | sed -E 's/.*version "([0-9]+)(\.([0-9]+))?.*/\1/; s/^1$/8/'
}

CURRENT_JAVA="${JAVA_HOME:+$JAVA_HOME/bin/}java"
CURRENT_MAJOR="$(java_major "$CURRENT_JAVA" 2>/dev/null || true)"
if ! [[ "$CURRENT_MAJOR" =~ ^[0-9]+$ ]] || [ "$CURRENT_MAJOR" -lt 21 ]; then
  for candidate in \
    "/Applications/Android Studio.app/Contents/jbr/Contents/Home" \
    "/opt/homebrew/opt/openjdk@21/libexec/openjdk.jdk/Contents/Home" \
    "/opt/homebrew/opt/openjdk@21" \
    "/Library/Java/JavaVirtualMachines/temurin-21.jdk/Contents/Home"; do
    cand_major="$(java_major "$candidate/bin/java" 2>/dev/null || true)"
    if [[ "$cand_major" =~ ^[0-9]+$ ]] && [ "$cand_major" -ge 21 ]; then
      export JAVA_HOME="$candidate"
      break
    fi
  done
fi

FINAL_JAVA="${JAVA_HOME:+$JAVA_HOME/bin/}java"
FINAL_MAJOR="$(java_major "$FINAL_JAVA" 2>/dev/null || true)"
if ! [[ "$FINAL_MAJOR" =~ ^[0-9]+$ ]] || [ "$FINAL_MAJOR" -lt 21 ]; then
  echo "check-android-anti-jump: JDK 21+ is required (set JAVA_HOME)." >&2
  exit 1
fi

# Resolve Android SDK if ANDROID_HOME / ANDROID_SDK_ROOT are unset.
if [ -z "${ANDROID_HOME:-}" ] && [ -n "${ANDROID_SDK_ROOT:-}" ]; then
  export ANDROID_HOME="$ANDROID_SDK_ROOT"
elif [ -z "${ANDROID_HOME:-}" ] && [ -d "$HOME/Library/Android/sdk/platforms" ]; then
  export ANDROID_HOME="$HOME/Library/Android/sdk"
fi
if [ -n "${ANDROID_HOME:-}" ]; then
  export ANDROID_SDK_ROOT="${ANDROID_SDK_ROOT:-$ANDROID_HOME}"
fi

cd "$ROOT/android"

if [ "$ALL_CHAT" -eq 1 ]; then
  echo "==> Running full :core:chatlist + :feature:chat unit test suites (workers=$MAX_WORKERS)"
  exec ./gradlew :core:chatlist:testDebugUnitTest :feature:chat:testDebugUnitTest --max-workers="$MAX_WORKERS"
fi

echo "==> Running Android Chat Anti-Jump Gate (workers=$MAX_WORKERS)"
exec ./gradlew testAndroidAntiJump --max-workers="$MAX_WORKERS"
