#!/bin/bash
# screen_switch.sh - R1 Screen Mode Switcher v2
# Kills ALL screen processes, waits for them to exit, then starts the requested mode.
# Usage: screen_switch.sh {clock|mirror|stop}

MODE="$1"
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"

log() {
    echo "[$(date '+%H:%M:%S')] $1" >&2
}

log "=== screen_switch.sh started, mode=$MODE ==="
log "SCRIPT_DIR=$SCRIPT_DIR"

# SDL environment variables for headless framebuffer
export SDL_FBDEV=/dev/fb0
export SDL_AUDIODRIVER=dummy
export SDL_DISPLAY=:0
export XDG_RUNTIME_DIR=/tmp
export PYGAME_HIDE_SUPPORT_PROMPT=1

# Find python3
PYTHON3=$(which python3 2>/dev/null)
if [ -z "$PYTHON3" ]; then
    log "ERROR: python3 not found in PATH"
    exit 1
fi
log "python3 found: $PYTHON3"

# Kill all screen processes and wait for them to fully exit
kill_all_screens() {
    log "Killing all screen processes..."

    pkill -f "screen_display.py" 2>/dev/null
    pkill -f "screen_receiver.py" 2>/dev/null

    # Wait up to 3 seconds for processes to exit gracefully
    local i
    for i in $(seq 1 30); do
        if ! pgrep -f "screen_display.py" > /dev/null 2>&1 && \
           ! pgrep -f "screen_receiver.py" > /dev/null 2>&1; then
            log "All screen processes exited (waited ${i} iterations)"
            break
        fi
        sleep 0.1
    done

    # Force kill if still running
    if pgrep -f "screen_display.py" > /dev/null 2>&1 || \
       pgrep -f "screen_receiver.py" > /dev/null 2>&1; then
        log "Force killing remaining processes..."
        pkill -9 -f "screen_display.py" 2>/dev/null
        pkill -9 -f "screen_receiver.py" 2>/dev/null
        sleep 0.2
    fi

    # Wait for framebuffer to be fully released
    log "Waiting 0.3s for framebuffer release..."
    sleep 0.3
}

case "$MODE" in
    clock)
        kill_all_screens
        SCRIPT_PATH="${SCRIPT_DIR}/screen_display.py"
        log "Starting clock display: $PYTHON3 -u $SCRIPT_PATH"
        if [ ! -f "$SCRIPT_PATH" ]; then
            log "ERROR: $SCRIPT_PATH not found!"
            exit 1
        fi
        exec "$PYTHON3" -u "$SCRIPT_PATH"
        ;;
    mirror)
        kill_all_screens
        SCRIPT_PATH="${SCRIPT_DIR}/screen_receiver.py"
        log "Starting mirror receiver: $PYTHON3 -u $SCRIPT_PATH"
        if [ ! -f "$SCRIPT_PATH" ]; then
            log "ERROR: $SCRIPT_PATH not found!"
            exit 1
        fi
        exec "$PYTHON3" -u "$SCRIPT_PATH"
        ;;
    stop)
        kill_all_screens
        log "Screen stop complete"
        exit 0
        ;;
    *)
        log "ERROR: Unknown mode '$MODE'. Usage: $0 {clock|mirror|stop}"
        exit 1
        ;;
esac
