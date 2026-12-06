# lazyzfs

面向 OpenZFS / TrueNAS SCALE 的终端交互工具（Go + Bubble Tea），结合 `rsync`、元数据去重与外部工具，将 ZFS 数据集级快照下沉到**文件/目录粒度**，提供类似 **Lazygit + Time Machine** 的体验。

## 核心特性

- **Lazygit 风格多面板 TUI**：Snapshots 时间轴（默认按当前递归目录变更去重）、Changed Files / 完整目录树、彩色 Diff / 原文预览、单文件 GitHub History 视图。
- **任意对比与安全恢复**：支持 `快照 ↔ LIVE`、`快照 A ↔ 快照 B`（`space` 固定基准）；恢复支持 `Soft` / `Hard`（`--delete`）、`Dry-Run` 预览、恢复前自动创建 `@pre-restore_*` 安全快照。
- **外部工具无缝接力**：一键唤起 `yazi` 浏览快照目录、`nvim -d` 交互合并、`$SHELL` 进入快照子会话。
- **全套 CLI + Zsh 补全**：一条 `eval "$(lazyzfs init zsh)"` 获得 `lz`、`ztm`、`zr`、`zcommit`、`zdrop`、`zlog`、`zdiff`、`zwd`/`zs`、`zl` 及 `HEAD~N` 补全。
- **Time Machine 嵌入式 Yazi 模式（`lazyzfs tm` / `ztm`）**：左栏极简快照时间轴 + 右栏原生满血 `yazi`（支持图片预览/插件），通过 Yazi DDS (`ya emit-to` / `ya sub cd`) 双向实时联动；独立匿名 `tmux` 会话（禁用 prefix、隐藏状态栏、不抢占外层 `tmux` 和 `Alt+hjkl`），左右任意窗格均可直接按 `[` / `]` 步进更旧/更新快照，`F6` / `Tab` / 鼠标切焦点。
- **零硬编码可配置**：所有快捷键、外部工具、提权策略均通过 `~/.config/lazyzfs/config.toml` 自定义。

---

## 编译与部署

```bash
# 本机静态编译（产出 bin/lazyzfs）
make build

# 编译并部署到 TrueNAS SCALE (Linux amd64，默认 HOST=truenas)
make deploy HOST=truenas

# 无 ZFS 环境本地体验（自动生成多快照沙盒）
./bin/lazyzfs --mock-demo /tmp/lazyzfs-demo
```

---

## 快速上手

### 1. Zsh 集成

在 `~/.zshrc`（或自动加载的函数文件）中加入：

```zsh
(( $+commands[lazyzfs] )) && eval "$(lazyzfs init zsh)"
```

常用命令：

| 命令 | 说明 |
| :--- | :--- |
| `lz [path]` | 启动 TUI，退出时自动 `cd` 到选中的快照/目录 |
| `ztm [--width PCT] [path]` | 启动 Time Machine 模式（左侧时间轴 + 右侧嵌入式 Yazi）；`q` 退出不改 shell 目录，`Q` 退出并 `cd` 到当前目录 |
| `zlog [path]` | 列出当前路径对应的 `HEAD` / `HEAD~N` 快照 |
| `zdiff [-s HEAD~N] [path...]` | 对比快照与 Live 差异 |
| `zhistory <file>` | 查看单文件去重变更历史 |
| `zr [--hard\|--soft] [-n] [-s SNAP] [paths...]` | 从快照恢复文件或目录（支持 `--` 分隔） |
| `zcommit [-m "msg"] [-f]` | 创建当前数据集快照 |
| `zdrop <HEAD~N \| name>` | 删除指定快照 |
| `zwd` (`zs`) / `zl` / `zsnap` | 在快照目录与 Live 目录间跳转（支持 `-p` 仅打印路径） |

### 2. TUI 常用快捷键

> 以下为默认键位，均可在 `config.toml` 中覆盖；TUI 内按 `?` 查看当前生效的完整快捷键。

| 区域 | 按键 | 功能 |
| :--- | :--- | :--- |
| **全局** | `1` / `2` / `3` / `tab` | 切换面板（Snapshots / Files / Preview） |
| | `/` / `esc` / `R` / `?` / `q` | 搜索过滤 / 取消 / 刷新 / 帮助 / 退出 |
| **Snapshots** | `f` | 切换“仅看当前递归目录有变化的快照（默认）” / “全部快照” |
| | `space` | 固定/取消固定基准快照（用于 `A ↔ B` 对比） |
| | `c` / `D` | 创建快照 / 删除快照 |
| | `r` / `y` / `S` | 恢复当前目录 / 用 `yazi` 打开 / 打开子 Shell |
| **Files** | `t` | 切换“变更文件列表” / “完整快照目录树” |
| | `H` | 进入选中文件的单文件历史视图（按 `b` 切换对比 Live / 上一版） |
| | `r` / `e` / `y` | 恢复选中项 / `nvim -d` 交互合并 / `yazi` 打开 |
| **Preview** | `v` / `z` | 切换 Diff 与原文视图 / 全屏缩放 |
| **鼠标** | 单击 / 双击 / 滚轮 | 点击切面板并选中行、悬停滚轮滚动（`Shift+滚轮` 横向滚动预览）、双击展开目录/缩放预览/聚焦 Yazi、弹窗点击按钮或外部关闭（`ui.mouse = false` 可关闭） |

### 3. Time Machine 嵌入式 Yazi 模式（`lazyzfs tm` / `ztm`）

```bash
lazyzfs tm [path]          # 默认左侧 28% 时间轴 + 右侧 72% 原生 Yazi
lazyzfs tm --width 24 .    # 自定义左侧时间轴宽度百分比（18-50）
```

- **双向实时联动（精准到文件）**：通过 `ya sub cd,hover` 持续追踪右侧 Yazi 当前目录与光标停留的文件/子目录；切换快照时优先通过 `ya emit-to reveal` 精准保持光标在同一文件上（若该快照中文件不存在则安全降级至最近存在目录，切回有该文件的快照时自动恢复定位）；右侧 Yazi 钻进子目录时，左侧自动切换为该子目录的快照时间轴。
- **任意窗格 `[` / `]` 快速穿越**：无论焦点在左侧时间轴还是右侧 Yazi，直接按 `[`（更旧快照）/ `]`（更新快照 / LIVE）即可原地穿越，无需切焦点。
- **嵌套 tmux 零冲突**：内部使用独立 socket + `prefix None` + `status off` + `escape-time 0`，完全不拦截外层总控 `tmux` 的 prefix 和 `Alt+h/j/k/l`；使用 `F6`（或左侧按 `Tab`/`Enter`、鼠标点击）切换左右焦点，按 `q` 退出不改 shell 目录，任意窗格按 `Q` 退出并 `cd` 到当前目录。

### 4. Yazi 快照恢复插件（`r` 键复用）

在只读 ZFS 快照路径（`/.zfs/snapshot/<snap>/...`）中，Yazi 默认的 `r`（重命名）不可用。安装内置插件后：
- 在 `/.zfs/snapshot/<snap>/...` 路径下按 `r`：弹窗确认并将选中项（支持多选）执行 **Hard 恢复**（`lazyzfs restore --hard`，默认自动创建 `pre-restore_*` 安全快照）回到对应 Live 路径；
- 在非快照路径（包括可写的 ZFS Live 目录）下按 `r`：自动回退为 Yazi 原生重命名，完全不影响日常使用；
- 在单独启动的 `yazi` 与 `lazyzfs tm`（`ztm`）中均可生效。

一键安装（会安全无损地合并到已有 `~/.config/yazi/keymap.toml`，不会覆盖原有配置）：

```bash
# 方式 1：直接通过 lazyzfs CLI 安装（默认 hard 模式，可选 --mode soft）
lazyzfs init yazi --install

# 方式 2：仓库内脚本
./scripts/install-yazi-plugin.sh
```

---

## 配置

生成带注释的默认配置模板：

```bash
mkdir -p ~/.config/lazyzfs
lazyzfs --print-default-config > ~/.config/lazyzfs/config.toml
lazyzfs --check-config
```

精简配置示例（`~/.config/lazyzfs/config.toml`）：

```toml
[privilege]
# 检测到免密 sudo 时自动静默提权并保留 HOME/PATH（可用 LAZYZFS_NO_ELEVATE=1 或 --no-elevate 临时关闭）
auto_elevate = true
zfs_sudo = "auto"       # auto | always | never
restore_sudo = true     # 非 root 时恢复默认走 sudo rsync

[restore]
default_mode = "soft"   # soft | hard
auto_snapshot_before = true

[keybindings.snapshots]
open_explorer = ["y", "o"]
```

---

## 开发文档

- [架构与无 ZFS 测试策略](docs/ARCHITECTURE.md)
- [可配置快捷键设计](docs/KEYBINDINGS.md)
- [开发里程碑](docs/ROADMAP.md)
