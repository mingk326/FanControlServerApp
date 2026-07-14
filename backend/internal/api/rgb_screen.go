package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"
)

// ========== RGB I2C constants ==========

const (
	rgbI2CAddr  = 0x26
	rgbRegMode  = 0x90
	rgbRegRed   = 0x92
	rgbRegGreen = 0x93
	rgbRegBlue  = 0x94
)

// ========== RGB state ==========

var (
	rgbState        = map[string]interface{}{"mode": 0, "red": 0, "green": 0, "blue": 0}
	rgbStateLock    sync.Mutex
	rgbI2CBus       = 1 // default bus for R1 devices
	rgbBusMutex     sync.Mutex
	rgbBusDetected  = false
)

// ========== Screen process management ==========

var (
	screenDisplayCmd     *exec.Cmd
	screenDisplayLock    sync.Mutex
	screenDisplayRunning = false

	screenMirrorCmd     *exec.Cmd
	screenMirrorLock    sync.Mutex
	screenMirrorRunning = false
)

// ScreenConfig represents screen display configuration.
type ScreenConfig struct {
	EnabledPages []int  `json:"enabled_pages"`
	SleepTimeout int    `json:"sleep_timeout"`
	Brightness   int    `json:"brightness"`
	ShowDate     bool   `json:"show_date"`
	Format24h    bool   `json:"24h_format"`
}

var defaultScreenConfig = ScreenConfig{
	EnabledPages: []int{0, 1, 2},
	SleepTimeout: 30,
	Brightness:   50,
	ShowDate:     true,
	Format24h:    false,
}

// ========== I2C helper functions ==========

// detectI2CBus scans /dev/i2c-* devices and uses i2cget to probe the
// controller at address 0x26. Tries bus 1 first (R1 default), then 0, 2-5.
// On failure, returns the default bus (1) so the user can still try setting RGB.
func detectI2CBus() int {
	rgbBusMutex.Lock()
	defer rgbBusMutex.Unlock()

	if rgbBusDetected {
		return rgbI2CBus
	}

	busesToTry := []int{1, 0, 2, 3, 4, 5}
	for _, bus := range busesToTry {
		devPath := fmt.Sprintf("/dev/i2c-%d", bus)
		if _, err := os.Stat(devPath); err != nil {
			continue
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		cmd := exec.CommandContext(ctx, "i2cget", "-f", "-y",
			strconv.Itoa(bus),
			fmt.Sprintf("0x%02x", rgbI2CAddr),
			fmt.Sprintf("0x%02x", rgbRegMode))
		_, err := cmd.CombinedOutput()
		cancel()

		if err == nil {
			rgbI2CBus = bus
			rgbBusDetected = true
			logrus.Infof("RGB: detected I2C controller on bus %d", bus)
			return bus
		}
	}

	logrus.Warnf("RGB: I2C bus auto-detection failed, using bus %d", rgbI2CBus)
	rgbBusDetected = true
	return rgbI2CBus
}

// i2cWrite writes a byte value to an I2C register using the i2cset command.
func i2cWrite(bus int, addr byte, reg byte, val byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "i2cset", "-f", "-y",
		strconv.Itoa(bus),
		fmt.Sprintf("0x%02x", addr),
		fmt.Sprintf("0x%02x", reg),
		fmt.Sprintf("0x%02x", val),
		"i")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("i2cset: %v %s", err, string(out))
	}
	return nil
}

// i2cRead reads a byte value from an I2C register using the i2cget command.
func i2cRead(bus int, addr byte, reg byte) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "i2cget", "-f", "-y",
		strconv.Itoa(bus),
		fmt.Sprintf("0x%02x", addr),
		fmt.Sprintf("0x%02x", reg))
	out, err := cmd.CombinedOutput()
	if err != nil {
		return 0, fmt.Errorf("i2cget: %v %s", err, string(out))
	}
	result := strings.TrimSpace(string(out))
	val, err := strconv.ParseInt(result, 0, 64)
	if err != nil {
		return 0, fmt.Errorf("parse '%s': %v", result, err)
	}
	return int(val), nil
}

// ========== RGB state functions ==========

// readRGBState reads the current RGB state (mode, red, green, blue) from the
// hardware and updates the cached state.
func readRGBState() map[string]interface{} {
	rgbStateLock.Lock()
	defer rgbStateLock.Unlock()

	bus := detectI2CBus()
	if bus >= 0 {
		mode, err := i2cRead(bus, rgbI2CAddr, rgbRegMode)
		if err == nil {
			red, _ := i2cRead(bus, rgbI2CAddr, rgbRegRed)
			green, _ := i2cRead(bus, rgbI2CAddr, rgbRegGreen)
			blue, _ := i2cRead(bus, rgbI2CAddr, rgbRegBlue)
			rgbState["mode"] = mode
			rgbState["red"] = red
			rgbState["green"] = green
			rgbState["blue"] = blue
		}
	}

	// Return a copy to avoid races during JSON marshalling.
	result := make(map[string]interface{}, len(rgbState))
	for k, v := range rgbState {
		result[k] = v
	}
	return result
}

// writeRGBState writes the RGB state (mode, red, green, blue) to the hardware.
func writeRGBState(mode, red, green, blue int) error {
	// Clamp values.
	if red < 0 {
		red = 0
	}
	if red > 255 {
		red = 255
	}
	if green < 0 {
		green = 0
	}
	if green > 255 {
		green = 255
	}
	if blue < 0 {
		blue = 0
	}
	if blue > 255 {
		blue = 255
	}
	if mode < 0 {
		mode = 0
	}
	if mode > 3 {
		mode = 3
	}

	bus := detectI2CBus()
	if bus < 0 {
		return fmt.Errorf("no I2C bus detected")
	}

	logrus.Infof("RGB: setting mode=%d R=%d G=%d B=%d (bus=%d)", mode, red, green, blue, bus)

	if err := i2cWrite(bus, rgbI2CAddr, rgbRegRed, byte(red)); err != nil {
		return fmt.Errorf("failed to set red: %w", err)
	}
	if err := i2cWrite(bus, rgbI2CAddr, rgbRegGreen, byte(green)); err != nil {
		return fmt.Errorf("failed to set green: %w", err)
	}
	if err := i2cWrite(bus, rgbI2CAddr, rgbRegBlue, byte(blue)); err != nil {
		return fmt.Errorf("failed to set blue: %w", err)
	}
	if err := i2cWrite(bus, rgbI2CAddr, rgbRegMode, byte(mode)); err != nil {
		return fmt.Errorf("failed to set mode: %w", err)
	}

	rgbStateLock.Lock()
	rgbState["mode"] = mode
	rgbState["red"] = red
	rgbState["green"] = green
	rgbState["blue"] = blue
	rgbStateLock.Unlock()

	logrus.Info("RGB: state updated successfully")
	return nil
}

// ========== Screen script / config path helpers ==========

// getScreenSwitchScript returns the path to screen_switch.sh.
func getScreenSwitchScript() string {
	dest := os.Getenv("TRIM_APPDEST")
	if dest != "" {
		return filepath.Join(dest, "target", "screen_switch.sh")
	}
	return "screen_switch.sh"
}

// getScreenLogPath returns the path for screen process logs.
func getScreenLogPath() string {
	if p := os.Getenv("TRIM_PKGVAR"); p != "" {
		return filepath.Join(p, "screen_display.log")
	}
	return "/tmp/screen_display.log"
}

// getScreenConfigPath returns the path to screen_config.json.
func getScreenConfigPath() string {
	if p := os.Getenv("TRIM_PKGVAR"); p != "" {
		return filepath.Join(p, "screen_config.json")
	}
	if p := os.Getenv("TRIM_APPDEST"); p != "" {
		return filepath.Join(p, "target", "screen_config.json")
	}
	return "screen_config.json"
}

// ========== Screen config load / save ==========

// loadScreenConfig loads the screen configuration from disk, falling back to
// sensible defaults when the file is missing or incomplete.
func loadScreenConfig() ScreenConfig {
	cfg := defaultScreenConfig
	data, err := os.ReadFile(getScreenConfigPath())
	if err != nil {
		return cfg
	}
	_ = json.Unmarshal(data, &cfg)
	// Don't override sleep_timeout=0 (user may want to disable auto-blank)
	if cfg.SleepTimeout < 0 {
		cfg.SleepTimeout = 0
	}
	if len(cfg.EnabledPages) == 0 {
		cfg.EnabledPages = []int{0, 1, 2}
	}
	return cfg
}

// saveScreenConfig writes the screen configuration to disk as JSON.
func saveScreenConfig(cfg ScreenConfig) {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return
	}
	path := getScreenConfigPath()
	_ = os.MkdirAll(filepath.Dir(path), 0755)
	_ = os.WriteFile(path, data, 0644)
	logrus.Infof("Screen config saved: pages=%v timeout=%d brightness=%d",
		cfg.EnabledPages, cfg.SleepTimeout, cfg.Brightness)
}

// ========== Screen brightness helpers ==========

// readScreenBrightness reads the current backlight brightness from
// /sys/class/backlight/*/brightness and returns it as a percentage along with
// the device name used as the source.
func readScreenBrightness() (int, string) {
	matches, _ := filepath.Glob("/sys/class/backlight/*/brightness")
	for _, brightPath := range matches {
		raw, err := os.ReadFile(brightPath)
		if err != nil {
			continue
		}
		val, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil {
			continue
		}
		maxPath := filepath.Join(filepath.Dir(brightPath), "max_brightness")
		maxVal := 255
		if maxRaw, err := os.ReadFile(maxPath); err == nil {
			if mv, err := strconv.Atoi(strings.TrimSpace(string(maxRaw))); err == nil {
				maxVal = mv
			}
		}
		if maxVal > 0 {
			source := filepath.Base(filepath.Dir(brightPath))
			return val * 100 / maxVal, source
		}
	}
	return 80, "default"
}

// setScreenBrightness sets the backlight brightness to the given percentage.
func setScreenBrightness(percent int) error {
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}

	matches, _ := filepath.Glob("/sys/class/backlight/*/brightness")
	for _, brightPath := range matches {
		maxPath := filepath.Join(filepath.Dir(brightPath), "max_brightness")
		maxVal := 255
		if maxRaw, err := os.ReadFile(maxPath); err == nil {
			if mv, err := strconv.Atoi(strings.TrimSpace(string(maxRaw))); err == nil {
				maxVal = mv
			}
		}
		val := percent * maxVal / 100
		if err := os.WriteFile(brightPath, []byte(fmt.Sprintf("%d\n", val)), 0644); err == nil {
			return nil
		}
	}
	return fmt.Errorf("no writable backlight device found")
}

// ========== Screen process management (via screen_switch.sh) ==========

// screenEnv returns the environment variables needed for SDL/Pygame based
// screen scripts to run headless on the framebuffer.
func screenEnv() []string {
	env := os.Environ()
	env = append(env,
		"SDL_FBDEV=/dev/fb0",
		"SDL_AUDIODRIVER=dummy",
		"SDL_DISPLAY=:0",
		"XDG_RUNTIME_DIR=/tmp",
		"PYGAME_HIDE_SUPPORT_PROMPT=1",
	)
	return env
}

// isScreenDisplayRunning reports whether the screen display (clock) process is
// currently running.
func isScreenDisplayRunning() bool {
	screenDisplayLock.Lock()
	defer screenDisplayLock.Unlock()
	return screenDisplayRunning
}

// isScreenMirrorRunning reports whether the screen mirror process is
// currently running.
func isScreenMirrorRunning() bool {
	screenMirrorLock.Lock()
	defer screenMirrorLock.Unlock()
	return screenMirrorRunning
}

// startScreenMode uses screen_switch.sh to kill ALL screen processes and start
// the requested mode. The script uses `exec` to replace itself with the python
// process, so the returned cmd tracks the actual python process.
// mode: "clock" or "mirror"
func startScreenMode(mode string) error {
	script := getScreenSwitchScript()
	if _, err := os.Stat(script); err != nil {
		return fmt.Errorf("screen_switch.sh not found at %s", script)
	}
	_ = os.Chmod(script, 0755)

	// Check prerequisites
	if _, err := exec.LookPath("python3"); err != nil {
		return fmt.Errorf("python3 not found in PATH: %w", err)
	}
	checkCmd := exec.Command("python3", "-c", "import pygame; print(pygame.version.ver)")
	checkCmd.Env = screenEnv()
	if out, err := checkCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("python3-pygame not installed: %w (output: %s)", err, string(out))
	}

	// Check bash availability
	if _, err := exec.LookPath("bash"); err != nil {
		return fmt.Errorf("bash not found in PATH: %w", err)
	}

	// Create log file
	logPath := getScreenLogPath()
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("failed to create screen log file: %w", err)
	}
	fmt.Fprintf(logFile, "=== Screen %s starting at %s ===\n", mode, time.Now().Format(time.RFC3339))
	fmt.Fprintf(logFile, "Script: %s, Mode: %s\n", script, mode)
	fmt.Fprintf(logFile, "Env: TRIM_PKGVAR=%s TRIM_APPDEST=%s\n", os.Getenv("TRIM_PKGVAR"), os.Getenv("TRIM_APPDEST"))
	logFile.Sync()

	// Execute the switch script — it kills all screen processes then execs python3
	cmd := exec.Command("bash", script, mode)
	cmd.Env = screenEnv()
	cmd.Stdout = logFile
	cmd.Stderr = logFile

	if err := cmd.Start(); err != nil {
		logFile.Close()
		return fmt.Errorf("failed to start screen %s: %w", mode, err)
	}

	// Save PID for race-condition-safe cleanup
	startedPID := cmd.Process.Pid

	// Track the process in the appropriate state variable
	if mode == "clock" {
		screenDisplayLock.Lock()
		screenDisplayCmd = cmd
		screenDisplayRunning = true
		screenDisplayLock.Unlock()
		logrus.Infof("Screen display started via switch script, PID=%d, log=%s", startedPID, logPath)
	} else {
		screenMirrorLock.Lock()
		screenMirrorCmd = cmd
		screenMirrorRunning = true
		screenMirrorLock.Unlock()
		logrus.Infof("Screen mirror started via switch script, PID=%d, log=%s", startedPID, logPath)
	}

	// Goroutine to wait for process exit and update state
	// Uses PID check to avoid race condition with previous goroutines
	go func() {
		err := cmd.Wait()
		if mode == "clock" {
			screenDisplayLock.Lock()
			// Only clear state if this is still the current cmd (avoids race with new start)
			if screenDisplayCmd == cmd {
				screenDisplayRunning = false
				screenDisplayCmd = nil
			}
			screenDisplayLock.Unlock()
			if err != nil {
				logrus.Errorf("Screen display process exited with error: %v (see %s)", err, logPath)
			} else {
				logrus.Info("Screen display process exited cleanly")
			}
		} else {
			screenMirrorLock.Lock()
			if screenMirrorCmd == cmd {
				screenMirrorRunning = false
				screenMirrorCmd = nil
			}
			screenMirrorLock.Unlock()
			logrus.Info("Screen mirror process exited")
		}
		logFile.Close()
	}()

	// Crash detection — wait long enough for the script to finish kill_all_screens
	// (up to ~0.5s with sleep 0.3) plus python3 startup (~0.5s)
	if mode == "clock" {
		time.Sleep(2000 * time.Millisecond)
		screenDisplayLock.Lock()
		alive := screenDisplayRunning
		screenDisplayLock.Unlock()
		if !alive {
			logData, _ := os.ReadFile(logPath)
			return fmt.Errorf("screen display crashed immediately (log: %s)", string(logData))
		}
	}

	return nil
}

// stopAllScreens uses screen_switch.sh to kill all screen processes without
// starting a new one.
func stopAllScreens() error {
	script := getScreenSwitchScript()
	if _, err := os.Stat(script); err != nil {
		// Fallback: try pkill directly if script not found
		_ = exec.Command("pkill", "-f", "screen_display.py").Run()
		_ = exec.Command("pkill", "-f", "screen_receiver.py").Run()
	} else {
		_ = os.Chmod(script, 0755)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "bash", script, "stop")
		cmd.Env = screenEnv()
		_ = cmd.Run()
	}

	// Update states
	screenDisplayLock.Lock()
	screenDisplayRunning = false
	screenDisplayCmd = nil
	screenDisplayLock.Unlock()

	screenMirrorLock.Lock()
	screenMirrorRunning = false
	screenMirrorCmd = nil
	screenMirrorLock.Unlock()

	logrus.Info("All screen processes stopped via switch script")
	return nil
}

// StartScreenDisplay starts the screen clock display.
// The switch script kills any existing screen process (including mirror) first.
func StartScreenDisplay() error {
	return startScreenMode("clock")
}

// StopScreenDisplay stops all screen processes.
func StopScreenDisplay() error {
	return stopAllScreens()
}

// StartScreenMirror starts the wireless display receiver.
// The switch script kills any existing screen process (including clock) first.
func StartScreenMirror() error {
	// Restore brightness — the screen display may have set it to 0 during auto-blank
	cfg := loadScreenConfig()
	_ = setScreenBrightness(cfg.Brightness)
	logrus.Infof("[Mirror] Restored brightness to %d%%", cfg.Brightness)
	return startScreenMode("mirror")
}

// StopScreenMirror stops the mirror and auto-starts the clock display.
func StopScreenMirror() error {
	// startScreenMode("clock") kills everything (including mirror) then starts clock
	return startScreenMode("clock")
}

// StopScreenMirrorNoAutoStart stops the mirror without auto-starting clock.
func StopScreenMirrorNoAutoStart() error {
	return stopAllScreens()
}

// ========== RGB handlers ==========

// rgbGet returns the current RGB state.
func (h *handler) rgbGet(c *gin.Context) {
	state := readRGBState()
	c.JSON(http.StatusOK, state)
}

// rgbSet sets the RGB state (mode, red, green, blue).
func (h *handler) rgbSet(c *gin.Context) {
	var req struct {
		Mode  int `json:"mode"`
		Red   int `json:"red"`
		Green int `json:"green"`
		Blue  int `json:"blue"`
	}
	if !bindJSON(c, &req) {
		return
	}
	if err := writeRGBState(req.Mode, req.Red, req.Green, req.Blue); err != nil {
		logrus.Errorf("[API] RGB 设置失败：%v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok": true,
		"state": gin.H{
			"mode":  req.Mode,
			"red":   req.Red,
			"green": req.Green,
			"blue":  req.Blue,
		},
	})
}

// ========== Screen handlers ==========

// screenStart starts the screen clock display.
// The switch script automatically kills any running mirror process first.
func (h *handler) screenStart(c *gin.Context) {
	if err := StartScreenDisplay(); err != nil {
		logrus.Errorf("[API] 启动屏幕显示失败：%v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// screenStop stops all screen processes (clock and mirror).
func (h *handler) screenStop(c *gin.Context) {
	if err := StopScreenDisplay(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// screenOff turns off the screen by stopping all screen processes and
// setting brightness to 0.
func (h *handler) screenOff(c *gin.Context) {
	_ = stopAllScreens()
	time.Sleep(300 * time.Millisecond)
	_ = setScreenBrightness(0)
	// Persist brightness=0 so screenStatus can detect "已熄屏"
	cfg := loadScreenConfig()
	cfg.Brightness = 0
	saveScreenConfig(cfg)
	logrus.Info("[API] 屏幕已关闭")
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// screenWake wakes the screen by unblanking the framebuffer and restoring
// brightness.
func (h *handler) screenWake(c *gin.Context) {
	if err := os.WriteFile("/sys/class/graphics/fb0/blank", []byte("0"), 0644); err != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = exec.CommandContext(ctx, "setterm", "--blank", "poke").Run()
	}
	cfg := loadScreenConfig()
	// 如果配置亮度为 0（熄屏时写入），恢复到默认 50%
	if cfg.Brightness == 0 {
		cfg.Brightness = 50
		saveScreenConfig(cfg)
	}
	_ = setScreenBrightness(cfg.Brightness)
	logrus.Infof("[API] 屏幕已唤醒，亮度=%d%%", cfg.Brightness)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// screenConfigGet returns the current screen configuration.
func (h *handler) screenConfigGet(c *gin.Context) {
	cfg := loadScreenConfig()
	c.JSON(http.StatusOK, cfg)
}

// screenConfigSet saves the screen configuration and applies it immediately.
func (h *handler) screenConfigSet(c *gin.Context) {
	var cfg ScreenConfig
	if !bindJSON(c, &cfg) {
		return
	}
	if cfg.Brightness == 0 {
		cfg.Brightness = 50
	}
	if cfg.SleepTimeout < 0 {
		cfg.SleepTimeout = 0
	}
	if len(cfg.EnabledPages) == 0 {
		cfg.EnabledPages = []int{0, 1, 2}
	}
	saveScreenConfig(cfg)
	_ = setScreenBrightness(cfg.Brightness)

	// Restart screen display if running to pick up new config.
	if isScreenDisplayRunning() {
		logrus.Info("[API] 重启屏幕显示以应用新配置")
		_ = StartScreenDisplay()
	}

	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// screenBrightness sets the screen backlight brightness.
func (h *handler) screenBrightness(c *gin.Context) {
	var req struct {
		Brightness int `json:"brightness"`
	}
	if !bindJSON(c, &req) {
		return
	}
	if req.Brightness < 0 {
		req.Brightness = 0
	}
	if req.Brightness > 100 {
		req.Brightness = 100
	}

	if err := setScreenBrightness(req.Brightness); err != nil {
		logrus.Warnf("[API] 设置亮度失败：%v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// Persist brightness into screen config.
	cfg := loadScreenConfig()
	cfg.Brightness = req.Brightness
	saveScreenConfig(cfg)

	logrus.Infof("[API] 屏幕亮度已设置为 %d%%", req.Brightness)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// screenMirrorStart starts the screen_receiver.py mirror process.
func (h *handler) screenMirrorStart(c *gin.Context) {
	if err := StartScreenMirror(); err != nil {
		logrus.Errorf("[API] 启动屏幕镜像失败：%v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// screenMirrorStop stops the screen_receiver.py mirror process.
func (h *handler) screenMirrorStop(c *gin.Context) {
	if err := StopScreenMirror(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// screenMirrorStatus returns whether the screen mirror process is running.
func (h *handler) screenMirrorStatus(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"running": isScreenMirrorRunning(),
		"port":    9876,
	})
}

// screenStatus returns the current screen mode status.
// Possible states: "off", "mirror", "clock", "default"
func (h *handler) screenStatus(c *gin.Context) {
	// 亮度为 0 = 熄屏，优先级最高，无论哪个进程在运行
	brightness := loadScreenConfig().Brightness
	if brightness == 0 {
		c.JSON(http.StatusOK, gin.H{"status": "off", "label": "已熄屏"})
		return
	}
	// brightness > 0
	if isScreenMirrorRunning() {
		c.JSON(http.StatusOK, gin.H{"status": "mirror", "label": "无线显示器模式"})
		return
	}
	if isScreenDisplayRunning() {
		c.JSON(http.StatusOK, gin.H{"status": "clock", "label": "屏幕触摸模式"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "default", "label": "飞牛默认界面"})
}

// ========== Fan Preset Watcher ==========

// getFanPresetPath returns the path to fan_preset.json.
func getFanPresetPath() string {
	if p := os.Getenv("TRIM_PKGVAR"); p != "" {
		return filepath.Join(p, "fan_preset.json")
	}
	if p := os.Getenv("TRIM_APPDEST"); p != "" {
		return filepath.Join(p, "target", "fan_preset.json")
	}
	return "fan_preset.json"
}

// StartFanPresetWatcher starts a goroutine that checks fan_preset.json every 2 seconds.
// When a new preset is detected, it calls applyPreset() to update fan mode and PWM.
// The controller's existing loop will then broadcast the updated state via WebSocket.
func StartFanPresetWatcher(applyPreset func(int) error) {
	logrus.Info("Fan preset watcher started (checking every 2s)")

	go func() {
		var prevMtime int64 = 0
		var prevPreset int = -1
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			path := getFanPresetPath()
			info, err := os.Stat(path)
			if err != nil {
				continue
			}
			mtime := info.ModTime().UnixNano()
			if mtime == prevMtime {
				continue // No change
			}
			prevMtime = mtime

			data, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			var p struct {
				Preset int `json:"preset"`
			}
			if err := json.Unmarshal(data, &p); err != nil {
				continue
			}
			if p.Preset == prevPreset {
				continue // Same preset value, file just re-touched
			}
			prevPreset = p.Preset
			logrus.Infof("Fan preset changed: %d", p.Preset)
			if err := applyPreset(p.Preset); err != nil {
				logrus.Errorf("Failed to apply fan preset: %v", err)
			}
		}
	}()
}
