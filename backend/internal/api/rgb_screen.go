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
	"syscall"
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
	PageInterval int    `json:"page_interval"`
	SleepTimeout int    `json:"sleep_timeout"`
	Brightness   int    `json:"brightness"`
	ShowDate     bool   `json:"show_date"`
	Format24h    bool   `json:"24h_format"`
}

var defaultScreenConfig = ScreenConfig{
	EnabledPages: []int{0, 1},
	PageInterval: 5,
	SleepTimeout: 30,
	Brightness:   80,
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

// getScreenDisplayScript returns the path to screen_display.py.
func getScreenDisplayScript() string {
	dest := os.Getenv("TRIM_APPDEST")
	if dest != "" {
		return filepath.Join(dest, "target", "screen_display.py")
	}
	return "screen_display.py"
}

// getScreenMirrorScript returns the path to screen_receiver.py.
func getScreenMirrorScript() string {
	dest := os.Getenv("TRIM_APPDEST")
	if dest != "" {
		return filepath.Join(dest, "target", "screen_receiver.py")
	}
	return "screen_receiver.py"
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
	if cfg.Brightness == 0 {
		cfg.Brightness = 80
	}
	if cfg.PageInterval == 0 {
		cfg.PageInterval = 5
	}
	if cfg.SleepTimeout == 0 {
		cfg.SleepTimeout = 30
	}
	if len(cfg.EnabledPages) == 0 {
		cfg.EnabledPages = []int{0, 1}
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
	logrus.Infof("Screen config saved: pages=%v interval=%d timeout=%d brightness=%d",
		cfg.EnabledPages, cfg.PageInterval, cfg.SleepTimeout, cfg.Brightness)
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

// ========== Screen display process management ==========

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

// isScreenDisplayRunning reports whether the screen display process is
// currently running.
func isScreenDisplayRunning() bool {
	screenDisplayLock.Lock()
	defer screenDisplayLock.Unlock()
	return screenDisplayRunning
}

// StartScreenDisplay starts the screen_display.py process.
func StartScreenDisplay() error {
	screenDisplayLock.Lock()
	defer screenDisplayLock.Unlock()

	if screenDisplayRunning {
		return fmt.Errorf("screen display already running")
	}

	script := getScreenDisplayScript()
	if _, err := os.Stat(script); err != nil {
		return fmt.Errorf("screen_display.py not found at %s", script)
	}

	cmd := exec.Command("python3", script)
	cmd.Env = screenEnv()
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start screen_display: %w", err)
	}

	screenDisplayCmd = cmd
	screenDisplayRunning = true
	logrus.Infof("Screen display started, PID=%d, script=%s", cmd.Process.Pid, script)

	go func() {
		cmd.Wait()
		screenDisplayLock.Lock()
		screenDisplayRunning = false
		screenDisplayCmd = nil
		screenDisplayLock.Unlock()
		logrus.Info("Screen display process exited")
	}()

	return nil
}

// StopScreenDisplay stops the screen_display.py process if it is running.
func StopScreenDisplay() error {
	screenDisplayLock.Lock()
	if !screenDisplayRunning || screenDisplayCmd == nil || screenDisplayCmd.Process == nil {
		screenDisplayRunning = false
		screenDisplayLock.Unlock()
		return nil
	}
	if err := screenDisplayCmd.Process.Signal(syscall.SIGTERM); err != nil {
		_ = screenDisplayCmd.Process.Kill()
	}
	screenDisplayLock.Unlock()

	logrus.Info("Screen display stopping, waiting for process to exit...")
	for i := 0; i < 30; i++ {
		time.Sleep(100 * time.Millisecond)
		screenDisplayLock.Lock()
		if !screenDisplayRunning || screenDisplayCmd == nil {
			screenDisplayLock.Unlock()
			break
		}
		screenDisplayLock.Unlock()
	}
	logrus.Info("Screen display process exited")
	return nil
}

// ========== Screen mirror process management ==========

// isScreenMirrorRunning reports whether the screen mirror process is
// currently running.
func isScreenMirrorRunning() bool {
	screenMirrorLock.Lock()
	defer screenMirrorLock.Unlock()
	return screenMirrorRunning
}

// StartScreenMirror starts the screen_receiver.py process. It first stops the
// normal screen display to free the framebuffer.
func StartScreenMirror() error {
	screenMirrorLock.Lock()
	if screenMirrorRunning {
		screenMirrorLock.Unlock()
		return nil
	}
	screenMirrorLock.Unlock()

	// Stop screen display first to free the framebuffer.
	if isScreenDisplayRunning() {
		_ = StopScreenDisplay()
		time.Sleep(200 * time.Millisecond)
	}

	screenMirrorLock.Lock()
	defer screenMirrorLock.Unlock()

	if screenMirrorRunning {
		return nil
	}

	script := getScreenMirrorScript()
	if _, err := os.Stat(script); err != nil {
		return fmt.Errorf("screen_receiver.py not found at %s", script)
	}

	cmd := exec.Command("python3", script)
	cmd.Env = screenEnv()
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start screen_mirror: %w", err)
	}

	screenMirrorCmd = cmd
	screenMirrorRunning = true
	logrus.Infof("Screen mirror started, PID=%d, script=%s", cmd.Process.Pid, script)

	go func() {
		cmd.Wait()
		screenMirrorLock.Lock()
		screenMirrorRunning = false
		screenMirrorCmd = nil
		screenMirrorLock.Unlock()
		logrus.Info("Screen mirror process exited")
	}()

	return nil
}

// StopScreenMirror stops the screen_receiver.py process if it is running.
func StopScreenMirror() error {
	screenMirrorLock.Lock()
	if !screenMirrorRunning || screenMirrorCmd == nil || screenMirrorCmd.Process == nil {
		screenMirrorRunning = false
		screenMirrorLock.Unlock()
		return nil
	}
	if err := screenMirrorCmd.Process.Signal(syscall.SIGTERM); err != nil {
		_ = screenMirrorCmd.Process.Kill()
	}
	screenMirrorLock.Unlock()

	logrus.Info("Screen mirror stopping, waiting for process to exit...")
	for i := 0; i < 30; i++ {
		time.Sleep(100 * time.Millisecond)
		screenMirrorLock.Lock()
		if !screenMirrorRunning || screenMirrorCmd == nil {
			screenMirrorLock.Unlock()
			break
		}
		screenMirrorLock.Unlock()
	}
	logrus.Info("Screen mirror process exited")
	return nil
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

// screenStart starts the screen_display.py process.
func (h *handler) screenStart(c *gin.Context) {
	if err := StartScreenDisplay(); err != nil {
		logrus.Errorf("[API] 启动屏幕显示失败：%v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// screenStop stops the screen_display.py process.
func (h *handler) screenStop(c *gin.Context) {
	if err := StopScreenDisplay(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// screenOff turns off the screen by stopping the display process and blanking
// the framebuffer.
func (h *handler) screenOff(c *gin.Context) {
	StopScreenDisplay()
	time.Sleep(200 * time.Millisecond)

	blankPath := "/sys/class/graphics/fb0/blank"
	err := os.WriteFile(blankPath, []byte("4"), 0644)
	if err != nil {
		logrus.Warnf("[API] 通过 sysfs 息屏失败：%v，尝试 setterm", err)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "setterm", "--blank", "force")
		if err2 := cmd.Run(); err2 != nil {
			logrus.Errorf("[API] 息屏失败：sysfs=%v, setterm=%v", err, err2)
			c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("failed: %v", err2)})
			return
		}
	}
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
	_ = setScreenBrightness(cfg.Brightness)
	logrus.Info("[API] 屏幕已唤醒")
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
		cfg.Brightness = 80
	}
	if cfg.PageInterval == 0 {
		cfg.PageInterval = 5
	}
	if cfg.SleepTimeout == 0 {
		cfg.SleepTimeout = 30
	}
	if len(cfg.EnabledPages) == 0 {
		cfg.EnabledPages = []int{0, 1}
	}
	saveScreenConfig(cfg)
	_ = setScreenBrightness(cfg.Brightness)

	// Restart screen display if running to pick up new config.
	if isScreenDisplayRunning() {
		logrus.Info("[API] 重启屏幕显示以应用新配置")
		_ = StopScreenDisplay()
		time.Sleep(500 * time.Millisecond)
		_ = StartScreenDisplay()
	}

	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// screenPreview returns the latest screen_preview.png if it exists and is
// fresh (within 10 seconds).
func (h *handler) screenPreview(c *gin.Context) {
	configPath := getScreenConfigPath()
	previewPath := filepath.Join(filepath.Dir(configPath), "screen_preview.png")

	info, err := os.Stat(previewPath)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "no preview available"})
		return
	}
	if time.Since(info.ModTime()) > 10*time.Second {
		c.JSON(http.StatusNotFound, gin.H{"error": "preview expired"})
		return
	}

	data, err := os.ReadFile(previewPath)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "no preview available"})
		return
	}

	c.Header("Cache-Control", "no-cache, no-store, must-revalidate")
	c.Header("Pragma", "no-cache")
	c.Data(http.StatusOK, "image/png", data)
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
