#!/bin/sh
set -e
export DISPLAY=:99

lock_file=/tmp/.X99-lock
socket_file=/tmp/.X11-unix/X99
xvfb_running=false

# Reuse Xvfb if this container is being restarted around an existing server.
# Otherwise remove only stale files left behind after its process exited.
if [ -f "$lock_file" ]; then
  xvfb_pid=$(tr -cd '0-9' < "$lock_file")
  if [ -n "$xvfb_pid" ] && kill -0 "$xvfb_pid" 2>/dev/null && [ -r "/proc/$xvfb_pid/cmdline" ]; then
    xvfb_cmd=$(tr '\000' ' ' < "/proc/$xvfb_pid/cmdline" 2>/dev/null || true)
    case "$xvfb_cmd" in
      *Xvfb*":99"*) xvfb_running=true ;;
    esac
  fi
  if [ "$xvfb_running" != true ]; then
    rm -f "$lock_file" "$socket_file"
  fi
fi

if [ "$xvfb_running" != true ]; then
  Xvfb :99 -screen 0 1920x1080x24 &
  xvfb_pid=$!
  attempts=0
  while [ ! -S "$socket_file" ]; do
    if ! kill -0 "$xvfb_pid" 2>/dev/null; then
      wait "$xvfb_pid" || true
      echo "Xvfb failed to start on display :99" >&2
      exit 1
    fi
    attempts=$((attempts + 1))
    if [ "$attempts" -ge 50 ]; then
      kill "$xvfb_pid" 2>/dev/null || true
      echo "Timed out waiting for Xvfb on display :99" >&2
      exit 1
    fi
    sleep 0.1
  done
fi

# Expose the Xvfb desktop over VNC for local troubleshooting.
x11vnc -display :99 -forever -shared -nopw -listen 0.0.0.0 -rfbport 5900 -quiet &

cd /app
exec ./zoombots
