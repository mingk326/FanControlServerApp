#!/usr/bin/env python3
"""
R1 Wireless Display Receiver
Receives JPEG frames via TCP and displays on R1 screen framebuffer.
"""

import os
import sys
import time
import signal
import socket
import struct
import threading
import io

# Constants
SCREEN_WIDTH = 376
SCREEN_HEIGHT = 960
FB_DEV = "/dev/fb0"
FONT_NAME = "WenQuanYi Micro Hei"
TCP_PORT = 9876
FPS = 60

# Colors
COLOR_BG = (11, 14, 20)
COLOR_TEXT = (226, 232, 240)
COLOR_TEXT_DIM = (100, 116, 139)
COLOR_ACCENT = (56, 189, 248)
COLOR_GREEN = (52, 211, 153)

# State
running = True
latest_frame = None  # JPEG bytes
frame_lock = threading.Lock()
client_connected = False
client_addr = ""
last_frame_time = 0
frame_count = 0
fps_timer = time.time()
current_fps = 0.0

# Environment setup - must be set before pygame is imported
os.environ["SDL_FBDEV"] = FB_DEV
os.environ["SDL_AUDIODRIVER"] = "dummy"
os.environ["SDL_DISPLAY"] = ":0"
os.environ["XDG_RUNTIME_DIR"] = "/tmp"
os.environ["PYGAME_HIDE_SUPPORT_PROMPT"] = "1"


def get_preview_path():
    """Get the screenshot preview save path."""
    pkgvar = os.environ.get("TRIM_PKGVAR")
    if pkgvar:
        return os.path.join(pkgvar, "screen_preview.png")
    return "/tmp/r1_screen_preview.png"


def signal_handler(signum, frame):
    """Handle SIGTERM/SIGINT for clean shutdown."""
    global running
    running = False


def recv_exact(sock, n):
    """Receive exactly n bytes from socket. Returns None on error/disconnect."""
    data = bytearray()
    while len(data) < n:
        try:
            chunk = sock.recv(n - len(data))
        except (socket.timeout, ConnectionError, OSError):
            return None
        if not chunk:
            return None
        data.extend(chunk)
    return bytes(data)


def frame_receiver_loop(sock, addr):
    """Thread target: continuously read frames from a connected client."""
    global latest_frame, client_connected, client_addr, last_frame_time, frame_count
    client_ip = addr[0] if isinstance(addr, tuple) else str(addr)
    with frame_lock:
        client_connected = True
        client_addr = client_ip
        last_frame_time = time.time()
        frame_count = 0
    try:
        sock.settimeout(5.0)
        while running:
            header = recv_exact(sock, 4)
            if header is None:
                break
            (length,) = struct.unpack(">I", header)
            if length == 0:
                # Ping / keepalive - ignore
                continue
            if length > 20 * 1024 * 1024:
                # Sanity guard against absurd sizes
                break
            jpeg_data = recv_exact(sock, length)
            if jpeg_data is None:
                break
            with frame_lock:
                latest_frame = jpeg_data
                last_frame_time = time.time()
                frame_count += 1
    except Exception:
        pass
    finally:
        with frame_lock:
            client_connected = False
            client_addr = ""
            latest_frame = None
        try:
            sock.close()
        except Exception:
            pass


def accept_loop(server_sock):
    """Thread target: accept incoming client connections."""
    while running:
        try:
            server_sock.settimeout(1.0)
            client_sock, addr = server_sock.accept()
        except socket.timeout:
            continue
        except OSError:
            break
        t = threading.Thread(target=frame_receiver_loop, args=(client_sock, addr), daemon=True)
        t.start()


def load_font(size):
    """Try to load a CJK-capable font with fallbacks."""
    import pygame
    candidates = [
        FONT_NAME,
        "Noto Sans CJK SC",
        "DejaVu Sans",
    ]
    for name in candidates:
        try:
            font = pygame.font.SysFont(name, size)
            if font is not None:
                return font
        except Exception:
            continue
    try:
        return pygame.font.Font(None, size)
    except Exception:
        return None


def draw_waiting_screen(screen, font_big, font_small, anim_phase):
    """Draw the waiting-for-connection screen."""
    import pygame
    screen.fill(COLOR_BG)

    # Title
    title = font_big.render("等待连接...", True, COLOR_TEXT)
    title_rect = title.get_rect(center=(SCREEN_WIDTH // 2, SCREEN_HEIGHT // 2 - 60))
    screen.blit(title, title_rect)

    # Animated dots indicator
    dot_count = int(anim_phase) % 4
    dot_text = "." * dot_count
    dots = font_big.render(dot_text, True, COLOR_ACCENT)
    dots_rect = dots.get_rect(center=(SCREEN_WIDTH // 2, SCREEN_HEIGHT // 2))
    screen.blit(dots, dots_rect)

    # Info text
    info_lines = [
        "R1 无线显示器",
        "TCP 端口: %d" % TCP_PORT,
        "等待 Windows 端推送画面",
    ]
    y = SCREEN_HEIGHT // 2 + 80
    for line in info_lines:
        text = font_small.render(line, True, COLOR_TEXT_DIM)
        text_rect = text.get_rect(center=(SCREEN_WIDTH // 2, y))
        screen.blit(text, text_rect)
        y += 28

    pygame.display.flip()


def draw_frame(screen, jpeg_data, font_small, show_info, client_ip):
    """Decode and draw a JPEG frame to the screen."""
    import pygame
    try:
        frame_surf = pygame.image.load(io.BytesIO(jpeg_data))
    except Exception:
        return

    # Scale to fit screen if needed
    fw, fh = frame_surf.get_size()
    if fw != SCREEN_WIDTH or fh != SCREEN_HEIGHT:
        frame_surf = pygame.transform.scale(frame_surf, (SCREEN_WIDTH, SCREEN_HEIGHT))

    screen.blit(frame_surf, (0, 0))

    # Optionally show connection info overlay briefly
    if show_info and client_ip:
        info_text = font_small.render("已连接: %s" % client_ip, True, COLOR_GREEN)
        bg_rect = info_text.get_rect(topleft=(8, 8))
        bg_rect.inflate_ip(12, 8)
        overlay = pygame.Surface((bg_rect.width, bg_rect.height), pygame.SRCALPHA)
        overlay.fill((0, 0, 0, 160))
        screen.blit(overlay, bg_rect.topleft)
        screen.blit(info_text, (14, 12))

    pygame.display.flip()


def save_preview(screen):
    """Save a scaled screenshot preview to disk."""
    import pygame
    try:
        small = pygame.transform.scale(screen, (SCREEN_WIDTH // 2, SCREEN_HEIGHT // 2))
        path = get_preview_path()
        d = os.path.dirname(path)
        if d and not os.path.isdir(d):
            try:
                os.makedirs(d, exist_ok=True)
            except Exception:
                pass
        pygame.image.save(small, path)
    except Exception:
        pass


def main():
    global running, current_fps, fps_timer, frame_count

    import pygame

    # Register signal handlers
    signal.signal(signal.SIGTERM, signal_handler)
    signal.signal(signal.SIGINT, signal_handler)

    # Initialize pygame display
    pygame.init()
    screen = None
    try:
        screen = pygame.display.set_mode(
            (SCREEN_WIDTH, SCREEN_HEIGHT), pygame.FULLSCREEN | pygame.NOFRAME
        )
    except Exception:
        try:
            screen = pygame.display.set_mode((SCREEN_WIDTH, SCREEN_HEIGHT), pygame.FULLSCREEN)
        except Exception:
            screen = pygame.display.set_mode((SCREEN_WIDTH, SCREEN_HEIGHT))

    pygame.display.set_caption("R1 Wireless Display Receiver")

    font_big = load_font(36)
    font_small = load_font(18)

    # Start TCP server
    server_sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    server_sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    try:
        server_sock.bind(("0.0.0.0", TCP_PORT))
    except OSError as e:
        sys.stderr.write("Failed to bind port %d: %s\n" % (TCP_PORT, e))
        screen.fill((0, 0, 0))
        pygame.display.flip()
        pygame.quit()
        sys.exit(1)
    server_sock.listen(1)

    accept_thread = threading.Thread(target=accept_loop, args=(server_sock,), daemon=True)
    accept_thread.start()

    # Rendering loop
    anim_phase = 0.0
    last_preview_time = 0.0
    info_display_until = 0.0
    last_client_state = False
    clock = pygame.time.Clock()

    while running:
        # Handle pygame events (allow quit)
        for event in pygame.event.get():
            if event.type == pygame.QUIT:
                running = False

        with frame_lock:
            has_frame = latest_frame is not None
            cur_frame = latest_frame
            is_connected = client_connected
            cur_ip = client_addr

        # When a client newly connects, show connection info for a few seconds
        if is_connected and not last_client_state:
            info_display_until = time.time() + 3.0
        last_client_state = is_connected

        show_info = time.time() < info_display_until

        if has_frame and cur_frame is not None:
            draw_frame(screen, cur_frame, font_small, show_info, cur_ip)
        else:
            draw_waiting_screen(screen, font_big, font_small, anim_phase)

        # FPS calculation
        frame_count_local = frame_count
        now = time.time()
        elapsed = now - fps_timer
        if elapsed >= 1.0:
            current_fps = frame_count_local / elapsed if elapsed > 0 else 0.0
            fps_timer = now
            frame_count = 0

        # Save preview screenshot every 2 seconds
        if now - last_preview_time >= 2.0:
            save_preview(screen)
            last_preview_time = now

        anim_phase += 0.05
        if anim_phase >= 4.0:
            anim_phase = 0.0

        clock.tick(FPS)

    # Clean shutdown
    try:
        screen.fill((0, 0, 0))
        pygame.display.flip()
    except Exception:
        pass
    try:
        server_sock.close()
    except Exception:
        pass
    pygame.quit()


if __name__ == "__main__":
    main()
