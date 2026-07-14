#!/usr/bin/env python3
"""
R1 Tool Screen Display v8.0
Page 0: Clock (time + date + weekday + fan info)
Page 1: CPU (temp ring + usage bars + fan + uptime)

Features:
- Smooth page transition with ease-out cubic animation (0.3s)
- Page follows finger during swipe (real-time tracking)
- Page only switches AFTER finger lifts AND swipe distance > 80px threshold
- 60 FPS rendering
- Pre-rendered page surfaces
- Data collection thread (CPU temp, CPU usage, memory, fan RPM/PWM)
- Signal handler for SIGTERM/SIGINT
- Config file reading (JSON) with hot-reload every 3 seconds (mtime check)
- Config-driven: page_interval, sleep_timeout, show_date, 24h_format, enabled_pages
- Screenshot capture for web preview (every 2 seconds, 50% scale = 188x480)
- Touch wake from sleep mode
"""

import os
import sys
import time
import signal
import math
import json
import threading
import datetime

# ========== Screen Constants ==========
SCREEN_WIDTH = 376
SCREEN_HEIGHT = 960
FB_DEV = "/dev/fb0"
FB_BLANK_PATH = "/sys/class/graphics/fb0/blank"
FPS = 60

# Swipe threshold (from R1 Toolbox: 80px)
SWIPE_THRESHOLD = 80

# ========== Colors ==========
COLOR_BG = (11, 14, 20)
COLOR_CARD = (30, 41, 59)
COLOR_TEXT = (226, 232, 240)
COLOR_TEXT_DIM = (100, 116, 139)
COLOR_ACCENT = (56, 189, 248)
COLOR_GREEN = (52, 211, 153)
COLOR_ORANGE = (251, 146, 60)
COLOR_RED = (248, 113, 113)
COLOR_YELLOW = (251, 191, 36)

# ========== Pages ==========
PAGE_CLOCK = 0
PAGE_CPU = 1
PAGE_COUNT = 2

# ========== Default Config ==========
DEFAULT_CONFIG = {
    "enabled_pages": [0, 1],
    "page_interval": 10,
    "sleep_timeout": 60,
    "brightness": 50,
    "show_date": True,
    "24h_format": True,
}

# ========== Global State ==========
running = True
current_page = PAGE_CLOCK

# Swipe state
swipe_active = False
swipe_start_x = 0
swipe_start_y = 0
swipe_last_x = 0
swipe_last_time = 0
finger_offset = 0.0  # pixel offset during active swipe (negative = left)

# Animation state (after finger release)
animating = False
anim_start_offset = 0.0
anim_target_offset = 0.0
anim_duration = 0.3  # seconds for page transition
anim_elapsed = 0.0
anim_switch_page = -1  # page to switch to after animation completes

# Sleep state
screen_blanked = False
last_touch_time = 0.0

# Auto-switch state
last_page_switch_time = 0.0

# Config state
config = dict(DEFAULT_CONFIG)
config_path = ""
config_last_mtime = 0
config_last_check = 0.0
last_applied_brightness = -1

# Screenshot state
last_screenshot_time = 0.0

# ========== Data Cache ==========
data_lock = threading.Lock()
data_cache = {
    "cpu_temp": 0.0,
    "cpu_usage": 0.0,
    "mem_usage": 0.0,
    "fan_rpm": 0,
    "fan_pwm": 0,
}

WEEKDAY_MAP = {
    0: "星期一", 1: "星期二", 2: "星期三",
    3: "星期四", 4: "星期五", 5: "星期六", 6: "星期日"
}


# ========== Environment Init ==========

def init_env():
    """Set SDL environment variables before pygame is imported."""
    os.environ.setdefault('XDG_RUNTIME_DIR', '/tmp')
    os.environ.setdefault('SDL_FBDEV', FB_DEV)
    os.environ.setdefault('SDL_DISPLAY', ':0')
    os.environ.setdefault('SDL_AUDIODRIVER', 'dummy')
    os.environ.setdefault('PYGAME_HIDE_SUPPORT_PROMPT', '1')


# ========== Config Functions ==========

def get_config_path():
    """Determine config file path based on environment variables."""
    trim_pkgvar = os.environ.get("TRIM_PKGVAR")
    if trim_pkgvar:
        return os.path.join(trim_pkgvar, "screen_config.json")
    trim_appdest = os.environ.get("TRIM_APPDEST")
    if trim_appdest:
        return os.path.join(trim_appdest, "target", "screen_config.json")
    return os.path.join(os.getcwd(), "screen_config.json")


def get_preview_path():
    """Determine screenshot preview path based on environment variables."""
    trim_pkgvar = os.environ.get("TRIM_PKGVAR")
    if trim_pkgvar:
        return os.path.join(trim_pkgvar, "screen_preview.png")
    return "/tmp/r1_screen_preview.png"


def load_config():
    """Load config from JSON file if it has been modified."""
    global config_last_mtime, config, current_page, last_applied_brightness

    try:
        mtime = os.path.getmtime(config_path)
    except (FileNotFoundError, OSError):
        return

    if mtime == config_last_mtime:
        return  # No change since last read

    config_last_mtime = mtime

    try:
        with open(config_path, 'r') as f:
            loaded = json.load(f)

        # Merge with defaults
        new_config = dict(DEFAULT_CONFIG)
        for key in DEFAULT_CONFIG:
            if key in loaded:
                new_config[key] = loaded[key]

        # Validate enabled_pages
        if not isinstance(new_config["enabled_pages"], list) or len(new_config["enabled_pages"]) == 0:
            new_config["enabled_pages"] = [0, 1]
        # Filter to only valid page indices
        new_config["enabled_pages"] = [p for p in new_config["enabled_pages"] if 0 <= p < PAGE_COUNT]
        if len(new_config["enabled_pages"]) == 0:
            new_config["enabled_pages"] = [0, 1]

        config.clear()
        config.update(new_config)

        # Ensure current_page is in enabled_pages
        if current_page not in config["enabled_pages"]:
            current_page = config["enabled_pages"][0]

        # Apply brightness if changed
        brightness = config.get("brightness", 50)
        if brightness != last_applied_brightness:
            set_brightness(brightness)
            last_applied_brightness = brightness

        print(f"Config loaded: {config}", file=sys.stderr)
    except Exception as e:
        print(f"Config load error: {e}", file=sys.stderr)


def check_config_reload():
    """Check if config file has been modified and reload if needed (every 3 seconds)."""
    global config_last_check
    now = time.time()
    if now - config_last_check >= 3.0:
        config_last_check = now
        load_config()


def set_brightness(value):
    """Try to set screen brightness (0-100) via sysfs backlight interface."""
    try:
        backlight_dir = "/sys/class/backlight"
        if not os.path.isdir(backlight_dir):
            return
        for entry in os.listdir(backlight_dir):
            bl = os.path.join(backlight_dir, entry)
            bright_path = os.path.join(bl, "brightness")
            max_path = os.path.join(bl, "max_brightness")
            if os.path.exists(bright_path) and os.path.exists(max_path):
                with open(max_path, 'r') as f:
                    max_val = int(f.read().strip())
                val = max(0, min(max_val, int(value * max_val / 100)))
                with open(bright_path, 'w') as f:
                    f.write(str(val))
                return
    except Exception:
        pass


# ========== Screen Blank/Wake ==========

def blank_screen():
    """Blank the screen to save power (write '4' to fb blank)."""
    global screen_blanked
    try:
        with open(FB_BLANK_PATH, 'w') as f:
            f.write("4")
        screen_blanked = True
        print("Screen blanked (sleep)", file=sys.stderr)
    except Exception as e:
        print(f"Blank error: {e}", file=sys.stderr)


def wake_screen():
    """Wake the screen from sleep (write '0' to fb blank)."""
    global screen_blanked
    try:
        with open(FB_BLANK_PATH, 'w') as f:
            f.write("0")
        screen_blanked = False
        print("Screen woke up", file=sys.stderr)
    except Exception as e:
        print(f"Wake error: {e}", file=sys.stderr)


# ========== Data Collection ==========

_prev_cpu_total = 0
_prev_cpu_idle = 0


def read_cpu_temp():
    """Read CPU temperature from hwmon sysfs."""
    try:
        for hwmon in os.listdir("/sys/class/hwmon"):
            try:
                with open(f"/sys/class/hwmon/{hwmon}/name", 'r') as f:
                    name = f.read().strip()
                if name in ("coretemp", "k10temp"):
                    for fn in os.listdir(f"/sys/class/hwmon/{hwmon}"):
                        if fn.startswith("temp") and fn.endswith("_input"):
                            try:
                                with open(f"/sys/class/hwmon/{hwmon}/{fn}", 'r') as fh:
                                    return int(fh.read().strip()) / 1000.0
                            except:
                                continue
            except:
                continue
    except:
        pass
    return 0.0


def read_cpu_usage():
    """Read CPU usage percentage from /proc/stat."""
    global _prev_cpu_total, _prev_cpu_idle
    try:
        with open("/proc/stat", 'r') as f:
            fields = f.readline().split()[1:]
        total = sum(int(x) for x in fields)
        idle = int(fields[3])
        if _prev_cpu_total == 0:
            _prev_cpu_total, _prev_cpu_idle = total, idle
            return 0.0
        d_total = total - _prev_cpu_total
        d_idle = idle - _prev_cpu_idle
        _prev_cpu_total, _prev_cpu_idle = total, idle
        if d_total <= 0:
            return 0.0
        return (1.0 - d_idle / d_total) * 100.0
    except:
        return 0.0


def read_mem_usage():
    """Read memory usage percentage from /proc/meminfo."""
    try:
        with open("/proc/meminfo", 'r') as f:
            lines = f.readlines()
        info = {}
        for line in lines:
            parts = line.split()
            if len(parts) >= 2:
                info[parts[0].rstrip(':')] = int(parts[1])
        total = info.get("MemTotal", 1)
        avail = info.get("MemAvailable", 0)
        return (1.0 - avail / total) * 100.0
    except:
        return 0.0


def read_fan():
    """Read fan RPM and PWM from IT87xx hwmon."""
    try:
        for hwmon in os.listdir("/sys/class/hwmon"):
            try:
                with open(f"/sys/class/hwmon/{hwmon}/name", 'r') as f:
                    name = f.read().strip()
                if name in ("it8628", "it8613", "it87", "it8728", "it8792"):
                    for i in range(1, 5):
                        fan_path = f"/sys/class/hwmon/{hwmon}/fan{i}_input"
                        pwm_path = f"/sys/class/hwmon/{hwmon}/pwm{i}"
                        if os.path.exists(fan_path):
                            try:
                                with open(fan_path, 'r') as f:
                                    rpm = int(f.read().strip())
                                pwm = 0
                                if os.path.exists(pwm_path):
                                    with open(pwm_path, 'r') as f:
                                        pwm = int(f.read().strip())
                                if rpm > 0:
                                    return rpm, pwm
                            except:
                                continue
            except:
                continue
    except:
        pass
    return 0, 0


def data_collector():
    """Background thread that collects system data every second."""
    while running:
        try:
            temp = read_cpu_temp()
            usage = read_cpu_usage()
            mem = read_mem_usage()
            rpm, pwm = read_fan()
            with data_lock:
                data_cache["cpu_temp"] = temp
                data_cache["cpu_usage"] = usage
                data_cache["mem_usage"] = mem
                data_cache["fan_rpm"] = rpm
                data_cache["fan_pwm"] = pwm
        except Exception as e:
            print(f"Data error: {e}", file=sys.stderr)
        time.sleep(1.0)


# ========== Drawing Helpers ==========

def get_temp_color(temp):
    """Return color based on temperature."""
    if temp < 40:
        return COLOR_GREEN
    elif temp < 50:
        return COLOR_YELLOW
    elif temp < 60:
        return COLOR_ORANGE
    return COLOR_RED


def draw_rounded_rect(surf, rect, radius, color, width=0):
    import pygame
    pygame.draw.rect(surf, color, rect, width, border_radius=radius)


def draw_progress_ring(surf, cx, cy, radius, percent, color, bg_color, width=10):
    import pygame
    pygame.draw.circle(surf, bg_color, (cx, cy), radius, width)
    if percent > 0:
        angle = int(360 * percent / 100)
        rect = pygame.Rect(cx - radius, cy - radius, radius * 2, radius * 2)
        pygame.draw.arc(surf, color, rect, -math.pi / 2,
                        -math.pi / 2 + angle * math.pi / 180, width)


def draw_progress_bar(surf, x, y, w, h, percent, color):
    import pygame
    draw_rounded_rect(surf, pygame.Rect(x, y, w, h), h // 2, (51, 65, 85))
    fill_w = int(w * min(100, max(0, percent)) / 100)
    if fill_w > 0:
        draw_rounded_rect(surf, pygame.Rect(x, y, fill_w, h), h // 2, color)


# ========== Page Renderers ==========

def render_clock_page(surf, fonts):
    """Render clock page to a surface."""
    import pygame
    surf.fill(COLOR_BG)

    now = datetime.datetime.now()
    if config.get("24h_format", True):
        time_str = now.strftime("%H:%M")
        ampm_str = ""
    else:
        time_str = now.strftime("%I:%M")
        ampm_str = now.strftime("%p")
    time_sec = now.strftime(":%S")
    date_str = now.strftime("%Y年%m月%d日")
    weekday = WEEKDAY_MAP[now.weekday()]

    # Title
    title = fonts['tiny'].render("HIKSEMI R1 TOOL", True, COLOR_TEXT_DIM)
    surf.blit(title, ((SCREEN_WIDTH - title.get_width()) // 2, 40))

    # Big time
    time_surf = fonts['huge'].render(time_str, True, COLOR_ACCENT)
    sec_surf = fonts['large'].render(time_sec, True, COLOR_TEXT_DIM)
    total_w = time_surf.get_width() + sec_surf.get_width() + 8
    tx = (SCREEN_WIDTH - total_w) // 2
    ty = SCREEN_HEIGHT // 2 - 80
    surf.blit(time_surf, (tx, ty))
    surf.blit(sec_surf, (tx + time_surf.get_width() + 8, ty + 20))

    # AM/PM indicator for 12-hour format
    if ampm_str:
        ampm_surf = fonts['small'].render(ampm_str, True, COLOR_TEXT_DIM)
        surf.blit(ampm_surf, ((SCREEN_WIDTH - ampm_surf.get_width()) // 2, ty + 65))

    # Date (only if show_date is enabled)
    show_date = config.get("show_date", True)
    if show_date:
        date_surf = fonts['medium'].render(date_str, True, COLOR_TEXT)
        surf.blit(date_surf, ((SCREEN_WIDTH - date_surf.get_width()) // 2, ty + 130))

    # Weekday (adjust position if date is hidden)
    wd_y = ty + 175
    if not show_date:
        wd_y = ty + 130
    wd_surf = fonts['medium'].render(weekday, True, COLOR_TEXT_DIM)
    surf.blit(wd_surf, ((SCREEN_WIDTH - wd_surf.get_width()) // 2, wd_y))

    # Fan info
    with data_lock:
        rpm = data_cache["fan_rpm"]
        pwm = data_cache["fan_pwm"]

    if rpm > 0:
        fan_y = ty + 260
        card_rect = pygame.Rect(40, fan_y, SCREEN_WIDTH - 80, 80)
        draw_rounded_rect(surf, card_rect, 12, COLOR_CARD)
        fan_label = fonts['small'].render("风扇", True, COLOR_TEXT_DIM)
        surf.blit(fan_label, (55, fan_y + 12))
        fan_val = fonts['medium'].render(f"{rpm} RPM", True, COLOR_GREEN)
        surf.blit(fan_val, (55, fan_y + 35))
        pwm_label = fonts['small'].render("PWM", True, COLOR_TEXT_DIM)
        surf.blit(pwm_label, (200, fan_y + 12))
        pwm_val = fonts['medium'].render(f"{pwm}", True, COLOR_ACCENT)
        surf.blit(pwm_val, (200, fan_y + 35))

    # Hint (only if CPU page is enabled and there are multiple pages)
    enabled = config.get("enabled_pages", [0, 1])
    if PAGE_CPU in enabled and len(enabled) > 1:
        hint = fonts['tiny'].render("← 左滑查看 CPU", True, COLOR_TEXT_DIM)
        surf.blit(hint, ((SCREEN_WIDTH - hint.get_width()) // 2, SCREEN_HEIGHT - 40))

    draw_page_indicator(surf, PAGE_CLOCK)


def render_cpu_page(surf, fonts):
    """Render CPU monitoring page to a surface."""
    import pygame
    surf.fill(COLOR_BG)

    # Title
    title = fonts['tiny'].render("HIKSEMI R1 TOOL", True, COLOR_TEXT_DIM)
    surf.blit(title, ((SCREEN_WIDTH - title.get_width()) // 2, 40))

    page_title = fonts['medium'].render("CPU 监控", True, COLOR_ACCENT)
    surf.blit(page_title, ((SCREEN_WIDTH - page_title.get_width()) // 2, 80))

    with data_lock:
        cpu_temp = data_cache["cpu_temp"]
        cpu_usage = data_cache["cpu_usage"]
        mem_usage = data_cache["mem_usage"]
        rpm = data_cache["fan_rpm"]
        pwm = data_cache["fan_pwm"]

    # Temperature ring
    cx = SCREEN_WIDTH // 2
    cy = 300
    radius = 90
    temp_percent = min(100, cpu_temp) if cpu_temp > 0 else 0
    temp_color = get_temp_color(cpu_temp)
    draw_progress_ring(surf, cx, cy, radius, temp_percent, temp_color, (51, 65, 85), 12)

    if cpu_temp > 0:
        temp_str = fonts['huge'].render(f"{cpu_temp:.0f}°", True, temp_color)
        surf.blit(temp_str, (cx - temp_str.get_width() // 2, cy - 40))
        temp_label = fonts['small'].render("CPU 温度", True, COLOR_TEXT_DIM)
        surf.blit(temp_label, (cx - temp_label.get_width() // 2, cy + 25))
    else:
        na_str = fonts['large'].render("N/A", True, COLOR_TEXT_DIM)
        surf.blit(na_str, (cx - na_str.get_width() // 2, cy - 25))

    # CPU Usage bar
    y = 460
    surf.blit(fonts['small'].render("CPU 使用率", True, COLOR_TEXT_DIM), (40, y))
    val_str = fonts['small'].render(f"{cpu_usage:.1f}%", True, COLOR_ACCENT)
    surf.blit(val_str, (SCREEN_WIDTH - 40 - val_str.get_width(), y))
    draw_progress_bar(surf, 40, y + 25, SCREEN_WIDTH - 80, 10, cpu_usage, COLOR_ACCENT)

    # Memory bar
    y = 520
    surf.blit(fonts['small'].render("内存使用", True, COLOR_TEXT_DIM), (40, y))
    val_str = fonts['small'].render(f"{mem_usage:.1f}%", True, COLOR_GREEN)
    surf.blit(val_str, (SCREEN_WIDTH - 40 - val_str.get_width(), y))
    draw_progress_bar(surf, 40, y + 25, SCREEN_WIDTH - 80, 10, mem_usage, COLOR_GREEN)

    # Fan card
    if rpm > 0:
        y = 590
        card_rect = pygame.Rect(40, y, SCREEN_WIDTH - 80, 100)
        draw_rounded_rect(surf, card_rect, 12, COLOR_CARD)
        surf.blit(fonts['small'].render("风扇转速", True, COLOR_TEXT_DIM), (55, y + 12))
        rpm_val = fonts['large'].render(f"{rpm}", True, COLOR_GREEN)
        surf.blit(rpm_val, (55, y + 35))
        surf.blit(fonts['tiny'].render("RPM", True, COLOR_TEXT_DIM), (55 + rpm_val.get_width() + 5, y + 55))
        surf.blit(fonts['small'].render("PWM 值", True, COLOR_TEXT_DIM), (200, y + 12))
        pwm_val = fonts['large'].render(f"{pwm}", True, COLOR_ACCENT)
        surf.blit(pwm_val, (200, y + 35))
        surf.blit(fonts['tiny'].render("/ 255", True, COLOR_TEXT_DIM), (200 + pwm_val.get_width() + 5, y + 55))

    # Uptime
    try:
        with open("/proc/uptime", 'r') as f:
            uptime = float(f.read().split()[0])
        days = int(uptime // 86400)
        hours = int((uptime % 86400) // 3600)
        mins = int((uptime % 3600) // 60)
        up_str = f"运行 {days}天 {hours}小时 {mins}分钟"
        up_surf = fonts['small'].render(up_str, True, COLOR_TEXT_DIM)
        surf.blit(up_surf, ((SCREEN_WIDTH - up_surf.get_width()) // 2, 720))
    except:
        pass

    # Hint (only if Clock page is enabled and there are multiple pages)
    enabled = config.get("enabled_pages", [0, 1])
    if PAGE_CLOCK in enabled and len(enabled) > 1:
        hint = fonts['tiny'].render("右滑返回时钟 →", True, COLOR_TEXT_DIM)
        surf.blit(hint, ((SCREEN_WIDTH - hint.get_width()) // 2, SCREEN_HEIGHT - 40))

    draw_page_indicator(surf, PAGE_CPU)


def draw_page_indicator(surf, page_idx):
    """Draw page indicator dots at bottom of screen (only for enabled pages)."""
    import pygame
    enabled = config.get("enabled_pages", [0, 1])
    count = len(enabled)
    if count <= 1:
        return  # Don't show indicator for single-page mode
    y = SCREEN_HEIGHT - 70
    spacing = 30
    total_w = (count - 1) * spacing
    start_x = (SCREEN_WIDTH - total_w) // 2
    for i, page in enumerate(enabled):
        x = start_x + i * spacing
        if page == page_idx:
            pygame.draw.circle(surf, COLOR_ACCENT, (x, y), 5)
        else:
            pygame.draw.circle(surf, COLOR_TEXT_DIM, (x, y), 3)


# ========== Swipe Handling ==========

def on_touch_down(x, y):
    """Finger touches screen."""
    global swipe_active, swipe_start_x, swipe_start_y, swipe_last_x, swipe_last_time
    global finger_offset, animating, last_touch_time

    # Always update touch time (resets sleep timer)
    last_touch_time = time.time()

    # If screen is blanked (sleeping), wake it and do NOT process as swipe
    if screen_blanked:
        wake_screen()
        return

    # Cancel any ongoing animation
    animating = False

    swipe_active = True
    swipe_start_x = x
    swipe_start_y = y
    swipe_last_x = x
    swipe_last_time = time.time()
    finger_offset = 0.0


def on_touch_move(x, y):
    """Finger moves on screen."""
    global swipe_last_x, swipe_last_time, finger_offset, last_touch_time

    if not swipe_active:
        return

    # Update touch time (prevents sleep during active swipe)
    last_touch_time = time.time()

    dx = x - swipe_start_x
    dy = y - swipe_start_y

    # Only respond to horizontal swipes (X dominant)
    if abs(dy) > abs(dx) and abs(dy) > 20:
        return  # vertical scroll, ignore

    enabled = config.get("enabled_pages", [0, 1])

    # Clamp offset to valid range based on current page
    if current_page == PAGE_CLOCK:
        # Page 0: can only swipe left (negative offset) if CPU page is enabled
        if PAGE_CPU in enabled:
            finger_offset = max(-SCREEN_WIDTH, min(0, dx))
        else:
            finger_offset = 0.0
    else:
        # Page 1: can only swipe right (positive offset) if Clock page is enabled
        if PAGE_CLOCK in enabled:
            finger_offset = min(SCREEN_WIDTH, max(0, dx))
        else:
            finger_offset = 0.0

    swipe_last_x = x
    swipe_last_time = time.time()


def on_touch_up(x, y):
    """Finger lifts off screen."""
    global swipe_active, animating, anim_start_offset, anim_target_offset
    global anim_elapsed, anim_switch_page, finger_offset

    if not swipe_active:
        return

    swipe_active = False
    dx = x - swipe_start_x
    enabled = config.get("enabled_pages", [0, 1])

    # Determine target based on swipe distance and enabled pages
    if current_page == PAGE_CLOCK:
        if dx < -SWIPE_THRESHOLD and PAGE_CPU in enabled:
            # Swipe left enough -> go to CPU page
            anim_start_offset = finger_offset  # negative
            anim_target_offset = -SCREEN_WIDTH
            anim_switch_page = PAGE_CPU
        else:
            # Not enough or target disabled -> snap back
            anim_start_offset = finger_offset
            anim_target_offset = 0.0
            anim_switch_page = -1
    else:
        if dx > SWIPE_THRESHOLD and PAGE_CLOCK in enabled:
            # Swipe right enough -> go to Clock page
            anim_start_offset = finger_offset  # positive
            anim_target_offset = SCREEN_WIDTH
            anim_switch_page = PAGE_CLOCK
        else:
            # Not enough or target disabled -> snap back
            anim_start_offset = finger_offset
            anim_target_offset = 0.0
            anim_switch_page = -1

    # Start animation
    animating = True
    anim_elapsed = 0.0
    finger_offset = 0.0  # animation takes over


def update_animation(dt):
    """Update page transition animation with ease-out cubic."""
    global animating, anim_elapsed, current_page, anim_switch_page
    global finger_offset, last_page_switch_time

    if not animating:
        return

    anim_elapsed += dt
    progress = min(1.0, anim_elapsed / anim_duration)

    # Ease-out cubic: 1 - (1-t)^3
    eased = 1.0 - (1.0 - progress) ** 3

    # Interpolate offset
    current_offset = anim_start_offset + (anim_target_offset - anim_start_offset) * eased

    # Store in finger_offset for rendering
    finger_offset = current_offset

    if progress >= 1.0:
        # Animation complete
        animating = False
        finger_offset = 0.0

        # Switch page if needed
        if anim_switch_page >= 0:
            current_page = anim_switch_page
            last_page_switch_time = time.time()
        anim_switch_page = -1


def get_render_offset():
    """Get current X offset for page rendering."""
    if swipe_active or animating:
        return finger_offset
    return 0.0


def auto_switch_page():
    """Auto-switch to the next enabled page (used by page_interval timer)."""
    global animating, anim_start_offset, anim_target_offset
    global anim_elapsed, anim_switch_page, finger_offset

    enabled = config.get("enabled_pages", [0, 1])
    if len(enabled) <= 1:
        return

    # Find current page index in enabled list
    try:
        idx = enabled.index(current_page)
    except ValueError:
        idx = 0

    # Next page (wrap around)
    next_idx = (idx + 1) % len(enabled)
    next_page = enabled[next_idx]

    if next_page == current_page:
        return

    # Determine animation direction
    if next_page > current_page:
        # Moving forward: swipe left animation
        anim_start_offset = 0.0
        anim_target_offset = -SCREEN_WIDTH
    else:
        # Moving backward: swipe right animation
        anim_start_offset = 0.0
        anim_target_offset = SCREEN_WIDTH

    anim_switch_page = next_page
    animating = True
    anim_elapsed = 0.0
    finger_offset = 0.0


# ========== Screenshot ==========

def save_screenshot(screen):
    """Save a downscaled screenshot (50% = 188x480) for web preview."""
    import pygame
    try:
        preview_path = get_preview_path()
        # Ensure target directory exists
        preview_dir = os.path.dirname(preview_path)
        if preview_dir and not os.path.exists(preview_dir):
            os.makedirs(preview_dir, exist_ok=True)
        # Scale to 50% to reduce file size
        small = pygame.transform.scale(screen, (SCREEN_WIDTH // 2, SCREEN_HEIGHT // 2))
        pygame.image.save(small, preview_path)
    except Exception as e:
        print(f"Screenshot error: {e}", file=sys.stderr)


# ========== Main ==========

def init_pygame():
    """Initialize pygame and create fullscreen display."""
    import pygame
    pygame.init()
    try:
        screen = pygame.display.set_mode(
            (SCREEN_WIDTH, SCREEN_HEIGHT),
            pygame.FULLSCREEN | pygame.NOFRAME
        )
    except Exception:
        screen = pygame.display.set_mode((SCREEN_WIDTH, SCREEN_HEIGHT))
    pygame.mouse.set_visible(False)
    return screen


def init_fonts():
    """Initialize fonts with fallback chain."""
    import pygame
    fonts = {}
    font_sizes = {'huge': 80, 'large': 48, 'medium': 32, 'small': 22, 'tiny': 16}
    font_names = ["WenQuanYi Micro Hei", "Noto Sans CJK SC", "DejaVu Sans"]

    # Find first available font from the fallback chain
    chosen_font = None
    for fname in font_names:
        if pygame.font.match_font(fname):
            chosen_font = fname
            break

    for name, size in font_sizes.items():
        if chosen_font:
            fonts[name] = pygame.font.SysFont(chosen_font, size)
        else:
            fonts[name] = pygame.font.Font(None, size)
    return fonts


def signal_handler(signum, frame):
    """Handle SIGTERM/SIGINT for clean shutdown."""
    global running
    running = False


def main():
    import pygame
    global running
    global last_touch_time, last_page_switch_time, last_screenshot_time
    global config_path, config_last_check

    init_env()

    # Determine config path and do initial load
    config_path = get_config_path()
    load_config()
    config_last_check = time.time()

    screen = init_pygame()
    fonts = init_fonts()

    signal.signal(signal.SIGTERM, signal_handler)
    signal.signal(signal.SIGINT, signal_handler)

    # Start data collection thread
    collector = threading.Thread(target=data_collector, daemon=True)
    collector.start()

    clock = pygame.time.Clock()
    last_time = time.time()
    last_touch_time = time.time()
    last_page_switch_time = time.time()
    last_screenshot_time = time.time()

    # Pre-render surfaces for both pages
    page_surfaces = [pygame.Surface((SCREEN_WIDTH, SCREEN_HEIGHT)) for _ in range(PAGE_COUNT)]

    while running:
        now = time.time()
        dt = now - last_time
        last_time = now

        # Check config reload (every 3 seconds, mtime-based)
        check_config_reload()

        # Handle events
        for event in pygame.event.get():
            if event.type == pygame.QUIT:
                running = False
            elif event.type == pygame.MOUSEBUTTONDOWN:
                on_touch_down(event.pos[0], event.pos[1])
            elif event.type == pygame.MOUSEMOTION:
                if swipe_active:
                    on_touch_move(event.pos[0], event.pos[1])
            elif event.type == pygame.MOUSEBUTTONUP:
                on_touch_up(event.pos[0], event.pos[1])
            elif event.type == pygame.FINGERDOWN:
                pos = (int(event.x * SCREEN_WIDTH), int(event.y * SCREEN_HEIGHT))
                on_touch_down(pos[0], pos[1])
            elif event.type == pygame.FINGERMOTION:
                if swipe_active:
                    pos = (int(event.x * SCREEN_WIDTH), int(event.y * SCREEN_HEIGHT))
                    on_touch_move(pos[0], pos[1])
            elif event.type == pygame.FINGERUP:
                pos = (int(event.x * SCREEN_WIDTH), int(event.y * SCREEN_HEIGHT))
                on_touch_up(pos[0], pos[1])

        # If screen is blanked (sleeping), skip rendering to save CPU
        if screen_blanked:
            clock.tick(10)  # Lower FPS when sleeping
            continue

        # Check sleep timeout
        sleep_timeout = config.get("sleep_timeout", 0)
        if sleep_timeout > 0:
            if now - last_touch_time > sleep_timeout:
                blank_screen()
                clock.tick(10)
                continue

        # Auto-switch pages (if page_interval > 0 and multiple pages enabled)
        page_interval = config.get("page_interval", 0)
        enabled = config.get("enabled_pages", [0, 1])
        if (page_interval > 0 and not swipe_active and not animating
                and len(enabled) > 1):
            if now - last_page_switch_time >= page_interval:
                auto_switch_page()

        # Update animation
        update_animation(dt)

        # Render only enabled pages to their surfaces
        if PAGE_CLOCK in enabled:
            render_clock_page(page_surfaces[PAGE_CLOCK], fonts)
        if PAGE_CPU in enabled:
            render_cpu_page(page_surfaces[PAGE_CPU], fonts)

        # Get current offset
        offset = get_render_offset()

        # Draw to screen with offset (page transition rendering)
        screen.fill(COLOR_BG)

        if current_page == PAGE_CLOCK:
            # Clock is main page
            screen.blit(page_surfaces[PAGE_CLOCK], (int(offset), 0))
            # If swiping left, show CPU page coming in from right
            if offset < 0:
                screen.blit(page_surfaces[PAGE_CPU], (int(offset) + SCREEN_WIDTH, 0))
        else:
            # CPU is main page
            screen.blit(page_surfaces[PAGE_CPU], (int(offset), 0))
            # If swiping right, show Clock page coming in from left
            if offset > 0:
                screen.blit(page_surfaces[PAGE_CLOCK], (int(offset) - SCREEN_WIDTH, 0))

        pygame.display.flip()

        # Save screenshot for web preview every 2 seconds
        if now - last_screenshot_time >= 2.0:
            last_screenshot_time = now
            save_screenshot(screen)

        clock.tick(FPS)

    # Cleanup
    if screen_blanked:
        wake_screen()
    screen.fill((0, 0, 0))
    pygame.display.flip()
    pygame.quit()


if __name__ == "__main__":
    main()
