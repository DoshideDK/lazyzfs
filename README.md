# lazyzfs

面向 OpenZFS / TrueNAS SCALE 的终端交互工具（Go + Bubble Tea），结合 `rsync`、元数据去重与外部工具，将 ZFS 数据集级快照下沉到**文件/目录粒度**，提供类似 **Lazygit + Time Machine** 的体验。

## 核心特性

- **Lazygit 风格多面板 TUI**：Snapshots 时间轴（默认按当前递归目录变更去重）、Changed Files / 完整目录树、彩色 Diff / 原文预览、单文件 GitHub History 视图。
- **任意对比与安全恢复**：支持 `快照 ↔ LIVE`、`快照 A ↔ 快照 B`（`space` 固定基准）；恢复支持 `Soft` / `Hard`（`--delete`）、`Dry-Run` 预览、恢复前自动创建 `@pre-restore_*` 安全快照。
- **外部工具无缝接力**：一键唤起 `yazi` 浏览快照目录、`nvim -d` 交互合并、`$SHELL` 进入快照子会话。
- **全套 CLI + Zsh 补全**：一条 `eval "$(lazyzfs init zsh)"` 获得 `lz`、`ztm`、`zr`、`zcommit`、`zdrop`、`zlog`、`zdiff`、`zwd`/`zs`、`zl` 及 `HEAD~N` 补全。
- **Time Machine 嵌入式 Yazi 模式（`lazyzfs tm` / `ztm`）**：左栏极简快照时间轴 + 右栏原生满血 `yazi`（支持图片预览/插件），通过 Yazi DDS (`ya emit-to` / `ya sub cd`) 双向实时联动；独立匿名 `tmux` 会话（禁用 prefix、隐藏状态栏、不抢占外层 `tmux` 和 `Alt+hjkl`），`F6` / `Tab` / 鼠标切焦点。
- **Yazi 原生 Time Machine 插件**：配合 `lazyzfs step` 与 Yazi 插件，在原生 Yazi 里按 `[` / `]` 原地穿越目录历史快照、`T` 弹出完整选择器。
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
| `ztm [--width PCT] [path]` | 启动 Time Machine 模式（左侧时间轴 + 右侧嵌入式 Yazi），退出自动 `cd` |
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

### 3. Time Machine 嵌入式 Yazi 模式（`lazyzfs tm` / `ztm`）

```bash
lazyzfs tm [path]          # 默认左侧 28% 时间轴 + 右侧 72% 原生 Yazi
lazyzfs tm --width 24 .    # 自定义左侧时间轴宽度百分比（18-50）
```

- **双向实时联动**：左侧 `j`/`k` 切换 `LIVE` 与历史快照，右侧 Yazi 通过 `ya emit-to` 毫秒级原地穿越；右侧 Yazi 钻进子目录时，左侧通过 `ya sub cd` 自动切换为该子目录的快照时间轴。
- **嵌套 tmux 零冲突**：内部使用独立 socket + `prefix None` + `status off` + `escape-time 0`，完全不拦截外层总控 `tmux` 的 prefix 和 `Alt+h/j/k/l`；使用 `F6`（或左侧按 `Tab`/`Enter`、鼠标点击）切换左右焦点，退出任意一侧自动关闭会话。

### 4. Yazi 原生 Time Machine 插件

配合 `lazyzfs step <older|newer|live> [path]`（默认按当前目录递归去重）：
- `[` / `]`：在 Yazi 中向更早 / 更新的有效快照穿越（顶栏右上角自动显示 `⏱ @<snap>`）
- `g L`：一键回到 `LIVE` 对应目录
- `T`：临时弹出完整 `lazyzfs`，选好时间点退出后 Yazi 自动跳转过去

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
