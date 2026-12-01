#!/bin/sh
set -e
export DISPLAY=:99
Xvfb :99 -screen 0 1920x1080x24 -n=24 &
sleep 1
cd /app
exec ./zoombots
