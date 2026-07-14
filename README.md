# FanControlServer Pro

> 飞牛私有云（fnOS）智能风扇与温度管理 + RGB 灯效控制 + 屏幕显示控制工具

基于 [guan-ry/FanControlServerApp](https://github.com/guan-ry/FanControlServerApp) 二次开发，新增 I2C RGB LED 控制、pygame 屏幕显示、抽屉式侧边导航等功能。

## 界面预览

<a href="./docs/images/screenshot1.png"><img src="./docs/images/screenshot1.png" width="400"></a>
<a href="./docs/images/screenshot2.png"><img src="./docs/images/screenshot2.png" width="400"></a>
<br>
<a href="./docs/images/screenshot3.png"><img src="./docs/images/screenshot3.png" width="400"></a>
<a href="./docs/images/screenshot4.png"><img src="./docs/images/screenshot4.png" width="400"></a>

## 功能特性

### 风扇控制

- 基于 Linux sysfs PWM 的多风扇独立控制
- 手动 / 曲线自动两种调速模式，支持 0-255 精确 PWM 值
- 每个风扇可独立选择温度源：CPU / GPU / 硬盘平均 / 最大值 / 指定硬盘
- 首次运行自动扫描风扇并写入配置
- 硬件指纹（stable_id）绑定，防止重启风扇路径变更
- 独立 goroutine 循环控制（每 2 秒），UI 关闭后风扇控制持续运行
- 风控算法：线性曲线插值、2°C 停转回滞、非对称温度平均、CPU 高温补偿、PWM 死区（阈值 8）

### RGB 灯效控制

- 通过 I2C 协议控制 RGB LED 灯（地址 0x26）
- 四种模式：关闭 / 常亮 / 彩虹 / 呼吸
- 0-255 精确 RGB 颜色调节，8 种预设颜色
- 自动探测 I2C 总线（优先 bus 1，兼容 bus 0/2-5）
- 使用 `i2cget` / `i2cset` 命令读写，无需额外驱动

| 模式 | 值 | 说明 |
| --- | --- | --- |
| 关闭 | 0 | 关闭 RGB 灯 |
| 常亮 | 1 | 保持固定颜色 |
| 彩虹 | 2 | 七彩循环流转 |
| 呼吸 | 3 | 颜色渐变呼吸效果 |

### 屏幕显示控制

- 支持 R1/R1X 设备小屏幕显示时钟和 CPU 温度
- pygame 帧缓冲渲染，60 FPS，376x960 竖屏分辨率
- 触摸滑动翻页，0.3s ease-out 立方平滑动画
- 触摸手势三阶段处理：按下（取消动画）→ 移动（跟踪偏移）→ 抬起（检查 80px 阈值）
- 亮度调节、息屏唤醒、屏幕预览
- 无线显示器模式（TCP 接收端，屏幕镜像）
- 配置自动重载（每 3 秒检查 config.json mtime）
- HDD 温度读取：优先内核 drivetemp hwmon，回退 smartctl

### 硬件监控

- 实时 CPU / GPU / 内存 / 硬盘温度及使用率
- 支持 NVMe / SATA 硬盘温度读取，区分活跃与待机状态
- 历史温度曲线图表（ECharts）
- IT87 家族芯片（it8628/it8613/it87）过滤，避免误检测

### 安全机制

- 过热保护：超过阈值自动全速运转
- 停转回滞：防止临界温度频繁启停
- 进程退出行为可选（保持当前或指定 PWM）
- 通过飞牛统一网关完成登录认证，写操作仅管理员可执行
- 网关 Header 透传：`X-Trim-Uid` / `X-Trim-Isadmin` / `X-Trim-Username`

### UI / UX

- 抽屉式侧边导航，默认隐藏，各页面均有菜单按钮
- 深色主题，iconify-icon 图标（风扇图标带旋转动画）
- WebSocket 实时推送，无需手动刷新
- 四个页面：风扇控制 / RGB 灯效 / 屏幕控制 / 关于
- 无外部 CDN 依赖，所有前端资源本地打包

## 技术栈

| 层级 | 技术 |
| --- | --- |
| 后端 | Go 1.24 + Gin + WebSocket + logrus + lumberjack |
| 前端 | Vite 6 + TypeScript 5 + Tailwind CSS 3 + ECharts 5 + iconify-icon |
| 屏幕脚本 | Python 3 + pygame + mss |
| 数据来源 | hwmon sysfs / smartctl / hdparm / nvidia-smi / i2c-tools |
| 部署平台 | 飞牛 fnOS（统一网关 + Unix Socket） |

## 系统要求

- 飞牛 fnOS V1.1.31+
- x86_64 架构
- Go 1.24+（构建时）
- Node.js 18+（构建时）
- 目标设备需安装：`i2c-tools`、`python3`、`pygame`、`smartmontools`

## 构建

### 1. 前端构建

```bash
cd frontend
npm install
npm run build
```

构建产物自动输出到 `backend/web/`（供 Go embed 内嵌）。

### 2. Go 后端交叉编译

```bash
cd backend
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o ../app/server/fancontrolserver .
```

### 3. 打包 FPK

```powershell
# Windows PowerShell
.\scripts\build.ps1
```

```bash
# Linux / macOS
./scripts/build.sh
```

脚本自动完成：前端编译 → Go 交叉编译（内嵌前端）→ fnpack 打包。

产物：`dist/*.fpk`

### 手动打包（无 fnpack）

如未安装 fnpack CLI，可手动双层 tar.gz 打包：

```bash
# 内层 app.tgz（仅 app/ 目录内容）
cd app && tar -czf ../app.tgz * && cd ..

# 外层 FPK（app.tgz + manifest + 图标 + cmd/ + config/ + wizard/）
tar -czf FanControlServer.fpk app.tgz manifest ICON.PNG ICON_256.PNG LICENSE cmd/ config/ wizard/
```

## 安装

1. 在飞牛 fnOS 应用中心选择「离线安装」
2. 上传 `FanControlServer.fpk` 文件
3. 按照向导完成安装
4. 安装后通过飞牛系统菜单 `/app/FanControlServer` 访问

> 注意：appname 为 `FanControlServer`，升级时需先卸载旧版本再安装新版本（appname 是应用唯一标识）。

## 目录结构

```
fcs-rgb-screen/
├── backend/                    # Go 后端源码
│   ├── main.go                 # 主入口（网关监听、SIGTERM 处理、embed 前端）
│   ├── go.mod / go.sum         # Go 依赖
│   ├── internal/
│   │   ├── api/
│   │   │   ├── router.go       # Gin 路由注册（风扇 + RGB + 屏幕 + WebSocket）
│   │   │   ├── rgb_screen.go   # RGB I2C 控制 + 屏幕显示管理（760+ 行）
│   │   │   ├── auth.go         # 网关登录态校验
│   │   │   └── gateway.go      # 网关 Header 解析
│   │   ├── driver/
│   │   │   ├── hwmon.go        # hwmon sysfs 温度读取
│   │   │   ├── gpu.go          # GPU 温度（nvidia-smi）
│   │   │   ├── smartctl.go     # smartctl 硬盘温度
│   │   │   └── system.go       # 系统信息
│   │   ├── service/
│   │   │   ├── controller.go   # 风扇控制核心算法
│   │   │   └── store.go        # 配置持久化
│   │   ├── model/
│   │   │   └── types.go        # 数据模型定义
│   │   └── logging/
│   │       └── logging.go      # 日志配置（lumberjack 滚动）
│   └── web/                    # 前端构建产物（go:embed 内嵌，gitignore）
│
├── frontend/                   # 前端源码
│   ├── index.html              # HTML 入口（侧边栏 + 四个页面 + 打赏弹窗）
│   ├── src/
│   │   └── main.ts             # TypeScript 主逻辑（页面切换 + 风扇/RGB/屏幕控制 + WebSocket）
│   ├── package.json            # npm 依赖
│   ├── vite.config.ts          # Vite 配置
│   ├── tailwind.config.js      # Tailwind 主题
│   └── postcss.config.js       # PostCSS
│
├── app/                        # 飞牛应用目录（打包后部署到 target/）
│   ├── server/
│   │   └── fancontrolserver    # Go 编译产物（Linux amd64，gitignore）
│   ├── target/
│   │   ├── screen_display.py   # 屏幕显示脚本（pygame 帧缓冲）
│   │   └── screen_receiver.py  # 无线显示器接收端（TCP）
│   └── ui/
│       ├── config              # 桌面入口配置（JSON，无后缀）
│       └── images/
│           ├── icon_64.png     # 桌面小图标
│           └── icon_256.png    # 应用中心大图标
│
├── cmd/                        # 飞牛生命周期脚本
│   ├── main                    # start/stop/status PID 管理
│   ├── install_init            # 安装钩子（依赖安装、权限配置）
│   ├── install_callback
│   ├── upgrade_init
│   ├── upgrade_callback
│   ├── config_init
│   ├── config_callback
│   ├── uninstall_init
│   └── uninstall_callback
│
├── config/                     # 飞牛权限/资源配置
│   ├── privilege               # 运行身份（root）
│   └── resource                # 资源声明（空）
│
├── wizard/                     # 飞牛安装/配置向导
│   ├── install
│   ├── upgrade
│   ├── config
│   └── uninstall
│
├── docs/                       # 文档与截图
│   └── images/
│       ├── screenshot1-4.png   # 界面截图
│       └── donate-qrcode.png   # 打赏二维码
│
├── manifest                    # 飞牛应用元数据（TOML，无后缀）
├── ICON.PNG                    # 桌面图标 72x72
├── ICON_256.PNG                # 应用中心图标 256x256
├── LICENSE                     # 开源许可证
├── .gitignore
└── README.md
```

## 架构概览

```
浏览器 ──HTTP/WS──> fnOS 统一网关 ──Unix Socket──> Go 后端 (Gin)
                                                      │
                                    ┌─────────────────┼─────────────────┐
                                    │                 │                 │
                              hwmon sysfs        i2c-tools         pygame 帧缓冲
                              (温度/PWM)         (RGB LED)          (屏幕显示)
                                    │                 │                 │
                              smartctl           0x26 控制器        /dev/fb0
                              (硬盘温度)          (模式/颜色)        376x960 竖屏
```

- 后端通过 Unix Socket (`app.sock`) 与 fnOS 网关通信，无需暴露 TCP 端口
- Socket 文件权限 `0666`，确保网关进程可访问
- 前端静态资源通过 Go `//go:embed` 内嵌到二进制中
- WebSocket 复用同一 Socket 连接，实现实时温度推送

## 配置文件

运行时配置保存在 `$TRIM_PKGVAR/config.json`（持久化，升级不丢失）：

```json
{
  "fans": [
    {
      "stable_id": "it8628-fan1",
      "label": "CPU 风扇",
      "mode": "auto",
      "manual_pwm": 128,
      "temp_source": "cpu",
      "curve": {
        "points": [
          {"temp": 30, "pwm": 0},
          {"temp": 50, "pwm": 100},
          {"temp": 70, "pwm": 200},
          {"temp": 85, "pwm": 255}
        ]
      }
    }
  ],
  "overheat_threshold": 80,
  "stop_hysteresis": 2
}
```

屏幕配置保存在 `$TRIM_PKGVAR/screen_config.json`：

```json
{
  "enabled_pages": [0, 1],
  "page_interval": 5,
  "sleep_timeout": 30,
  "brightness": 80,
  "show_date": true,
  "24h_format": false
}
```

## RGB I2C 寄存器

| 寄存器 | 地址 | 说明 |
| --- | --- | --- |
| 模式 | 0x90 | 0=关闭, 1=常亮, 2=彩虹, 3=呼吸 |
| 红色 | 0x92 | 0-255 |
| 绿色 | 0x93 | 0-255 |
| 蓝色 | 0x94 | 0-255 |

I2C 控制器地址：`0x26`，默认总线：`1`（R1 设备）

## 版本历史

| 版本 | 说明 |
| --- | --- |
| v2.0.5 | 关于页面添加二改作者信息 |
| v2.0.4 | RGB 模式映射修正、各页面添加菜单按钮、新增关于页面、打赏移至关于页 |
| v2.0.3 | RGB 模式映射修复、侧边栏改为抽屉式、移除关闭应用时息屏 |
| v2.0.2 | 侧边栏点击标题展开/空白收起、iconify-icon 图标、风扇旋转动画 |
| v2.0.1 | RGB I2C 检测修复（i2cget 替代 i2cdetect）、侧边栏收起 |
| v2.0.0 | 初始版本：移植 RGB 控制 + 屏幕显示 + 侧边导航 |
| v1.3.5 | 原作者 guan-ry 的 FanControlServer 基础版本 |

## 作者

| 角色 | GitHub |
| --- | --- |
| 原作者 | [guan-ry](https://github.com/guan-ry) |
| 二改作者 | [mingk326](https://github.com/mingk326) |

## 开源信息

- GitHub 仓库：[mingk326/FanControlServerApp](https://github.com/mingk326/FanControlServerApp)
- 原项目：[guan-ry/FanControlServerApp](https://github.com/guan-ry/FanControlServerApp)
- 问题反馈：[GitHub Issues](https://github.com/mingk326/FanControlServerApp/issues)

## Star History

<a href="https://www.star-history.com/?repos=mingk326%2FFanControlServerApp&repos=guan-ry%2FFanControlServerApp&type=date&legend=top-left">
 <picture>
   <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/chart?repos=mingk326/FanControlServerApp&repos=guan-ry/FanControlServerApp&type=date&theme=dark&legend=top-left" />
   <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/chart?repos=mingk326/FanControlServerApp&repos=guan-ry/FanControlServerApp&type=date&legend=top-left" />
   <img alt="Star History Chart" src="https://api.star-history.com/chart?repos=mingk326/FanControlServerApp&repos=guan-ry/FanControlServerApp&type=date&legend=top-left" />
 </picture>
</a>

## 支持项目

如果这个项目对你有帮助，欢迎请作者喝杯咖啡

<a href="./docs/images/donate-qrcode.png">
    <img src="./docs/images/donate-qrcode.png" width="360" alt="打赏二维码" />
</a>

## License

本项目继承原作者的开源许可证，详见 [LICENSE](./LICENSE)。
