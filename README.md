# flashsnap — 极致轻量的跨平台 Linux X11 截图 / 动图 / 长图 / 录屏工具

专为 **Linux X11（完美兼容 EL8 / glibc 2.28 / gd-linux / CentOS / Rocky / Ubuntu 等）** 打造的纯 Go 静态单文件工具：
- **零 CGO / 零 glibc 依赖 / 零 GTK/Qt/Cairo/xclip 运行时依赖**：单文件静态 ELF，直接拷贝即可运行，完全规避 glibc 2.28 版本不兼容问题。
- **极致性能与超低资源占用**：基于 X11 **MIT-SHM** 零拷贝截屏与界面渲染，复用帧缓冲，常驻守护进程仅占约 **8–15 MB 内存**、待机 **~0% CPU**。
- **全功能覆盖（优先打磨截图 / 动图 / 长图）**：
  1. **交互式区域截图**：全屏冻结、窗口自动吸附、8 方向缩放与像素级微调、4x 放大镜与 `#RRGGBB` 取色、内置轻量标注（矩形 / 箭头 / 画笔 / 马赛克 / 撤销）、贴图置顶（Pin）、复制到剪贴板（内存）与保存到本地磁盘。
  2. **动图录制（GIF / 无损 24-bit APNG）**：高速 5-bit 直方图中位切分量化 + Bayer 4x4 有序抖动（无闪烁、体积小）+ 脏矩形增量编码 + 静止帧延时合并，录屏时显示非侵入式镂空红框与实时悬浮 HUD。
  3. **长图滚动拼接（自动滚动 + 手动滚动双模式）**：XTest 自动滚轮滚动或手动滚动实时拼接；自动识别并去重**粘性固定顶栏/底栏**、屏蔽右侧滚动条与闪烁光标干扰、触底自动结束；同时保存本地并写入剪贴板。
  4. **视频录制**：自动检测系统 `ffmpeg` 实时管道编码 H.264 MP4 / VP9 WebM（自动补齐奇数宽高）；若目标机未安装 `ffmpeg`，无缝降级为**内置零依赖纯 Go MJPEG-AVI** 编码。
  5. **系统状态栏托盘图标 + 可视化设置页面**：`flashsnap daemon` 启动即自动在状态栏挂载闪电取景框图标（自适应 D-Bus `StatusNotifierItem` 与原生 X11 `XEmbed` 托盘，支持左键截屏 / 右键菜单），点击 `Settings...` 或运行 `flashsnap settings` 打开内嵌可视化设置中心，支持键盘实时录制自定义快捷键、调节全项参数并热重载生效。
  6. **全局快捷键唤起 & 热重载自定义**：原生 X11 `GrabKey`（自动处理 NumLock/CapsLock 掩码），支持可视化页面、命令行或 JSON 配置文件随时自定义，无需重启守护进程。
  7. **跨平台架构**：原生支持 Linux X11，内置 Windows（纯 Go Win32 API 零 CGO）与 macOS 后端，支持四端一键静态交叉编译。


## 效果展示

以下均为 flashsnap 在真实 X11 桌面上的实际输出（`flashsnap shot --region` / `flashsnap gif`）：

| 区域截图 (PNG) | 动图录制 (GIF) |
|---|---|
| <img src="docs/screenshot.png" width="420"> | <img src="docs/demo.gif" width="420"> |


---

## 快速部署（目标机：x86_64 / EL8 / glibc 2.28 / X11）

```bash
# 1. 将编译好的静态二进制放到 PATH 中
chmod +x flashsnap-linux-amd64
sudo mv flashsnap-linux-amd64 /usr/local/bin/flashsnap

# 2. 启动后台守护进程（状态栏托盘图标 + 全局快捷键 + 剪贴板常驻，仅 ~10-15 MB 内存）
flashsnap daemon &

# 3. 打开可视化设置页面（支持键盘录制快捷键与全部参数可视化配置）
flashsnap settings

# 4. 可选：配置开机自启（XDG autostart + systemd --user）
flashsnap install-autostart
```

---

## 默认全局快捷键与自定义

| 动作 | 默认快捷键 | 说明 |
|---|---|---|
| `region` | `Ctrl+Alt+A` | 区域截图（支持标注 / 贴图 / 一键切动图、长图、录屏） |
| `fullscreen` | `Ctrl+Alt+F` | 全屏截图 |
| `gif` | `Ctrl+Alt+G` | 区域动图录制（GIF / APNG） |
| `long` | `Ctrl+Alt+L` | 区域长图滚动拼接 |
| `video` | `Ctrl+Alt+V` | 区域视频录制 |
| `pin` | `Ctrl+Alt+P` | 区域截屏并置顶贴图 |
| `stop` | `Ctrl+Alt+S` | 立即结束当前动图 / 长图 / 视频录制 |

自定义快捷键（立即对运行中的 `flashsnap daemon` 生效）：

```bash
# 修改区域截图快捷键为 Super+Shift+S 或 Print
flashsnap config set-hotkey region "Super+Shift+S"
flashsnap config set-hotkey gif "Ctrl+Shift+G"
flashsnap config set-hotkey long "Ctrl+Shift+L"

# 禁用某个快捷键
flashsnap config set-hotkey pin none

# 修改默认保存目录
flashsnap config set-dir ~/Pictures/screenshots

# 查看完整配置 (~/.config/flashsnap/config.json)
flashsnap config show
```


### 用 PrintScreen 键唤起

```bash
flashsnap config set-hotkey region Print          # PrintScreen 唤起区域截图
flashsnap config set-hotkey fullscreen "Ctrl+Print"
flashsnap config set-hotkey gif "Shift+Print"
```

`Print` / `PrintScreen` / `PrtSc` 均可识别，守护进程运行时立即生效。

> [!NOTE]
> 大多数桌面环境默认已把 `Print` 绑给自带截图工具。按键被占用时，flashsnap 会在日志里提示
> `cannot bind ... already grabbed by another program` 并**只跳过该键**，其它快捷键不受影响。
> 先到系统设置里解绑自带截图的 `Print`（Xfce：设置 → 键盘 → 应用程序快捷键；GNOME：设置 → 键盘 → 截图；KDE：快捷键 → Spectacle），
> 再 `flashsnap config reload` 即可。

---

## 交互选区界面快捷操作

- **左键拖拽**：自由框选区域；**悬停窗口单击**：直接吸附选中整个窗口
- **拖拽边框/8个控制点** 或 **方向键**（按住 `Shift` 步进 10px）：精确微调选区
- **悬停按 `C`**：复制光标处像素的 `#RRGGBB` 色值到剪贴板
- **标注工具**：`1` 矩形 / `2` 箭头 / `3` 画笔 / `4` 马赛克打码 / `Ctrl+Z`（或 `Z`）撤销 / `Ctrl+Y`（或 `Ctrl+Shift+Z`、`Y`）重做
- **执行动作**：
  - `Enter` 或选区内双击：确认（截图模式下复制到内存，动图/长图/视频模式下立即开始）
  - `S`：保存到本地磁盘；`Ctrl+S`：同时复制到内存并保存到本地磁盘
  - `G`：转为录制动图；`L`：转为长图拼接；`V`：转为视频录制；`P`：置顶贴图
  - `Esc` 或空闲时右键：取消；已选区时右键：重新选区

---

## 常用命令行用法

```bash
# 静态截图
flashsnap                              # 交互区域截图
flashsnap shot --full --copy --save    # 全屏截图，同时复制到剪贴板并保存本地
flashsnap shot --region 100,100,800,600 -o out.png
flashsnap shot --monitor 0 --delay 2 --save

# 动图录制（GIF / 无损 APNG）
flashsnap gif                          # 框选区域录制 GIF（同时复制 image/gif 动图流与文件引用）
flashsnap gif --copy-only              # 仅复制动图到剪贴板（不存保存目录，兼容浏览器与微信/飞书）
flashsnap gif --save-mode memory       # 纯内存复制 image/gif（完全不落盘）
flashsnap gif --fps 15 --scale 0.8 --duration 10 -o demo.gif
flashsnap gif --format apng -o lossless.apng

# 长图滚动截图
flashsnap long                         # 框选区域自动滚动拼接（保存并复制 PNG 到剪贴板）
flashsnap long --copy-only             # 仅复制长图到剪贴板（纯内存不落盘）
flashsnap long --manual                # 手动滚动拼接模式
flashsnap long --ticks 5 --delay-ms 250 -o page.png

# 视频录制
flashsnap video                        # 框选区域录屏（优先 FFmpeg MP4，无 FFmpeg 自动降级纯 Go AVI）
flashsnap video --fps 30 --format mp4 --audio -o demo.mp4
flashsnap video --format avi -o no_ffmpeg.avi

# 贴图置顶 & 状态
flashsnap pin                          # 框选截图并置顶悬浮（左键拖动、滚轮缩放、右键/Esc 关闭）
flashsnap pin --file out.png           # 将已有图片置顶悬浮
flashsnap stop                         # 停止进行中的录制/长图
flashsnap status                       # 查看守护进程、显示器、FFmpeg 状态及快捷键
```

---

## 本地交叉编译

```bash
make all           # 一键构建 linux-amd64 / linux-arm64 / windows-amd64 / darwin-arm64
make linux-amd64   # 仅构建 EL8 / glibc 2.28 兼容静态 x86_64 二进制
make test          # 运行全量单元测试
```
