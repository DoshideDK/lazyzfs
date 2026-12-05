# lazyzfs 架构设计文档

## 1. 项目定位

`lazyzfs` 是一个面向 ZFS 快照的终端交互工具（Go + Bubble Tea），核心理念是将 ZFS 原生数据集级快照的能力，通过 `rsync`、元数据 `lstat` 与差异对比，下沉到**文件/目录粒度**，融合：

- **Lazygit 范式**：多面板协作、双快照/Live 对比、安全恢复弹窗、快捷键驱动。
- **Time Machine / GitHub History 范式**：按路径过滤的 `HEAD~N` 时间线、单文件真实变更历史（自动折叠未改动快照）。
- **外部工具无缝接力**：选定任意时间点，一键唤起 `yazi` 浏览快照目录、`nvim -d` 交互合并、`delta`/`difft` 渲染 diff。

---

## 2. 技术栈

- **语言**：Go (`>= 1.23`, 当前环境 `go1.27.4`)
- **TUI 框架**：Charm 生态
  - `github.com/charmbracelet/bubbletea`（Elm 架构状态机 + `tea.ExecProcess` 外部程序接力）
  - `github.com/charmbracelet/lipgloss`（样式与自适应布局）
  - `github.com/charmbracelet/bubbles`（viewport / textinput / spinner 等基础组件）
- **配置解析**：`github.com/BurntSushi/toml`
- **内置 Diff**：纯 Go unified diff 实现（作为无 `delta`/`difft` 时的零依赖兜底）
- **外部工具集成（均支持配置替换）**：`rsync`、`yazi`、`$EDITOR`/`nvim -d`、`delta`/`difft`

---

## 3. 分层架构与目录规划

Core 逻辑与 TUI 完全解耦，确保同一套核心能力既可驱动 TUI，也可复用于子命令和自动化测试。

```text
lazyzfs/
├── cmd/lazyzfs/
│   └── main.go                 # CLI 入口（支持路径参数、--mock 沙盒模式、--config）
├── internal/
│   ├── config/
│   │   ├── config.go           # TOML 配置结构、默认值与 XDG 路径加载
│   │   └── keymap.go           # Action 注册表、快捷键解析、冲突检测、动态 Help 渲染
│   ├── backend/
│   │   ├── backend.go          # Backend 接口定义（ZFS 操作抽象层）
│   │   ├── real.go             # 真实 ZFS 实现（findmnt / zfs CLI）
│   │   └── mock.go             # 无 ZFS 沙盒实现（基于本地目录 + 硬链接模拟 COW）
│   ├── core/
│   │   ├── context.go          # Live <-> .zfs/snapshot 路径解析与 HEAD~N 映射
│   │   ├── history.go          # 并发 lstat 扫描与单文件变更去重引擎
│   │   ├── diff.go             # 目录/文件差异引擎（zfs diff 优先 + walk/rsync 降级）
│   │   └── restore.go          # rsync 封装（Soft/Hard/Dry-run + Pre-restore 自动快照）
│   └── tui/
│       ├── app.go              # 顶层 Model、异步任务调度（context 取消防抖）
│       ├── layout.go           # 响应式面板布局计算
│       ├── exec.go             # tea.ExecProcess 封装（yazi / nvim -d / sudo rsync）
│       ├── components/         # 快照列表、文件变更树、Diff 视口、底部 Help Bar
│       └── modals/             # Restore 确认窗、Commit 输入窗、Drop 确认窗、快捷键速查窗
└── docs/
    ├── ARCHITECTURE.md         # 本文件
    ├── KEYBINDINGS.md          # 语义化快捷键与可配置方案
    └── ROADMAP.md              # 分阶段开发拆解与验收标准
```

---

## 4. 核心抽象设计

### 4.1 `Backend` 接口（解耦 ZFS 依赖的关键）

```go
type Snapshot struct {
    Name      string    // 不含 dataset@ 前缀，如 "20261206_020000"
    Dataset   string    // 如 "tank/home"
    CreatedAt time.Time // 创建时间（用于倒序排列与展示）
    UsedBytes uint64    // 占用空间（可选展示）
}

type DiffEntry struct {
    Kind    DiffKind // Added (+), Removed (-), Modified (M), Renamed (R)
    RelPath string   // 相对 mountpoint 的路径
    OldPath string   // 仅 Renamed 时有值
}

type Backend interface {
    // 从任意路径（live 或 .zfs/snapshot 内）解析数据集与挂载点
    ResolveDataset(absPath string) (dataset, mountpoint string, err error)

    // 按创建时间倒序列出快照
    ListSnapshots(dataset string) ([]Snapshot, error)

    // 快照增删
    CreateSnapshot(dataset, snapName string) error
    DestroySnapshot(dataset, snapName string) error

    // 尝试调用 ZFS 原生 diff；若无权限或不支持，返回 ErrDiffUnavailable 触发上层降级
    DiffSnapshots(dataset, fromSnap, toSnap string) ([]DiffEntry, error)
}
```

### 4.2 路径与 `HEAD~N` 上下文（沿用 `zfs.zsh` 理念）

- 无论用户从 live 目录还是 `.zfs/snapshot/<snap>/...` 内启动 `lazyzfs [path]`，统一归一化为：
  - `Dataset`（如 `tank/home`）
  - `Mountpoint`（如 `/home`）
  - `RelPath`（如 `/dk/project` 或 `/dk/project/main.go`）
  - `InitialSnap`（若在快照目录内启动，自动高亮该快照）
- `HEAD` / `HEAD~N` 默认在**过滤后快照列表**（仅包含 `RelPath` 存在的快照）上编号。

### 4.3 高性能历史去重与差异策略

1. **单文件 / 目录历史去重（Time Machine / GitHub File History）**
   - 单文件：并发对每个快照中的 `<mountpoint>/.zfs/snapshot/<snap><relPath>` 执行 `os.Lstat`，利用 ZFS COW 特性折叠连续元数据一致的快照，标记 `Modified`、`Created`、`Deleted` 并计算体积变化。
   - 目录（`changed-only` 过滤）：并发检测相邻快照对。快路径通过 `HasChangesContext` 流式读取 `zfs diff -H` 输出，**一旦在目标子树下命中首条变更立即终止子进程早停返回**；降级路径同样支持早停并发目录树比对。
2. **目录变更列表与缓存**
   - **快路径**：通过 `DiffSnapshotsContext` 调用 `zfs diff -H`（支持 `context.Context` 随时取消），O(变更数) 获取结果并按 `RelPath` 前缀过滤；`RealBackend` 缓存 `dataset -> mountpoint` 与 `auto` sudo 提权状态，避免重复 fork。
   - **降级路径**：当 `zfs diff` 返回权限不足（未配置 `zfs allow`）时，自动降级为针对 `RelPath` 子树的**并发锁步目录比对**（基于 `os.ReadDir` 归并 + `Mode`/`Size`/`ModTime` 元数据判定，不跨快照全量读盘）。
   - **TUI 非阻塞交互**：默认开启 `changed-only` 时不再阻塞界面，先立即展示全部快照并加载 `HEAD` diff，后台算完变更集合后无缝收起未变更快照并保持当前选中；配合 75ms 光标防抖与会话级 diff / changed-set 内存缓存（刷新或快照变更时清空）。
3. **Diff 渲染管线**
   - 先读取前 8 KiB 进行二进制早退嗅探，避免大二进制文件触发完整读取。
   - 文本 unified diff 优先调用系统 `diff -u`（Myers 算法，支持 `context` 取消），不可用或超限时自动降级为内置纯 Go `go-difflib`（带最大行数保护）。
   - 若用户配置或系统存在 `delta` / `difft`，缓存二进制路径并通过 pipe 渲染 ANSI 输出（`difft` 直接运行，跳过 unified diff 计算）。

### 4.4 安全恢复机制（对应 `zr`）

恢复操作必须经过确认弹窗，提供三个明确选项：
1. **恢复模式**：`Soft`（不删 live 多余文件） / `Hard`（`rsync --delete` 严格对齐快照）。
2. **Dry-Run 预览**：弹窗内一键运行 `rsync --dry-run --itemize-changes`，实时展示将改动/删除的文件清单。
3. **安全网（默认开启）**：`Auto-snapshot before restore`，执行恢复前自动创建 `@pre-restore_<YYYYMMDD_HHMMSS>` 快照，彻底兜底误操作。

### 4.5 权限策略

- 读操作全程免 `sudo`。
- 推荐用户在 ZFS 机器上配置原生权限委派：`sudo zfs allow <user> snapshot,destroy,diff <dataset>`。
- 若权限不足需要 `sudo` 执行 `rsync` 或 `zfs`，通过 `tea.ExecProcess` 临时交出终端控制权，让用户正常输入密码并看到实时进度，结束后按任意键返回 TUI。

---

## 5. 视图与交互流

### 5.1 双主视图

1. **Workspace 视图（默认，类 Lazygit 三栏）**
   - 左上：**Snapshots**（`HEAD~N` 时间轴，支持 `[f]` 过滤仅看有变更的快照、`[space]` 固定 Base 快照做 `A ↔ B` 对比）。
   - 左下：**Changed Files / Tree**（当前选中快照与 Live/Base 的变更文件列表，支持切换目录树模式）。
   - 右侧：**Preview / Diff**（Diff 视图 ↔ 原文内容视图一键切换）。
2. **File History 视图（类 GitHub File History）**
   - 传入文件路径启动 `lazyzfs foo.go`，或在 Workspace 中对任意文件触发 `file_history` 进入。
   - 左侧展示经过 `lstat` 去重后的有效版本节点；右侧实时联动显示 `选定版 ↔ 上一版` 或 `选定版 ↔ Live` 的 diff。

### 5.2 外部工具接力

通过 `tea.ExecProcess` 实现终端控制权无缝切换：
- `open_explorer`（默认 `y`）：打开 `yazi "<snap_target_dir>"`。
- `open_difftool`（默认 `e`）：对文件执行 `nvim -d -R "<snap_file>" "<live_file>"`（左侧只读，右侧可编辑合并）。
- `open_shell`（默认 `S`）：在目标快照目录启动 `$SHELL` 子会话，退出后返回 TUI。

---

## 6. 无 ZFS 环境下的完整测试策略

由于 ZFS 快照对上层应用只暴露 **CLI 元数据** 和 **`.zfs/snapshot/` 目录树** 两个边界，本项目采用 **4 层测试体系**，在无 ZFS 机器上即可覆盖绝大多数真实逻辑：

| 测试层级 | 覆盖范围 | 实现方式 |
| :--- | :--- | :--- |
| **L1 单元测试** | 路径归一化、`HEAD~N` 解析、`zfs diff` 各类特殊字符输出解析、TOML 配置与快捷键冲突检测 | `go test` + 真实 OpenZFS 输出 fixture |
| **L2 沙盒集成测试** | 并发 `lstat` 历史去重、真实 `rsync` Soft/Hard/Dry-run、Pre-restore 自动快照、目录差异降级 | `MockBackend` 在 `t.TempDir()` 构建真实 `.zfs/snapshot/<snap>/` 目录，并用**硬链接 (`os.Link`)** 模拟 ZFS COW 共享 inode 行为 |
| **L3 TUI 状态机测试** | 面板导航、自定义快捷键重映射、异步 diff 加载与 `context` 取消、恢复/创建/删除弹窗流转 | 直接向 `App.Update(tea.KeyMsg)` 注入按键事件并断言模型状态与渲染输出 |
| **L4 交互式人工验证** | 无 ZFS 环境下直接运行完整 TUI、实测 `yazi` / `nvim -d` 终端切换与配色布局 | `lazyzfs --mock <demo_dir>`（内置 demo 场景生成器，一键生成多快照测试目录） |

> **实机 ZFS 冒烟项（回到 ZFS 环境后 2 分钟核验）**：
> 1. `findmnt` / `zfs list` 在嵌套子数据集（nested datasets）下的路径归属。
> 2. `zfs diff` 在包含空格/中文/重命名文件时的八进制转义解码。
> 3. `zfs allow` 委派权限与无权限降级路径的实际表现。


---

## 7. Time Machine 模式（嵌入式 Yazi `lazyzfs tm` + 原生 Yazi 插件）

### 7.1 嵌入式 Yazi 分屏编排（`lazyzfs tm` / `internal/tm`）
- **无感匿名 `tmux` 布局**：创建独立 socket（`tmux -L lazyzfs-tm-<pid>`）与临时配置（`prefix None`、`unbind-key -a`、`status off`、`escape-time 0`、`allow-passthrough on`、`set-hook -g pane-exited "kill-server"`），完全不干扰外层总控 `tmux` 及 `Alt+hjkl`，`F6` / 左侧 `Tab`/`Enter` / 鼠标切换左右焦点。
- **双向实时联动（零侵入用户 Yazi 配置）**：
  - **左 → 右**：左侧 `lazyzfs --tm-sidebar`（[internal/tui/tm_sidebar.go](file:///home/dk/lazyzfs/internal/tui/tm_sidebar.go)）以普通用户运行（`--no-elevate` + `zfs_sudo="auto"`），光标切换快照时防抖触发 `ya emit-to <client-id> cd <snap_dir>`，右侧原生 Yazi 毫秒级原地穿越。
  - **右 → 左**：后台监听 `ya sub cd` 过滤对应 `<client-id>` 的事件（带回显去重防循环），右侧钻进子目录时左侧自动同步时间轴。

### 7.2 原生 Yazi 插件 + `lazyzfs step`

零 `tmux` 依赖、极低耦合的原生 Yazi 时间穿越体验：
- **后端命令**（[internal/cli/cli.go](file:///home/dk/lazyzfs/internal/cli/cli.go)）：`lazyzfs step <older|newer|live> [path]`，基于当前目录解析 ZFS 上下文并输出 `<target_dir>\t<label>\t<snap_name>\t<dataset>`（目标目录在旧快照不存在时自动回退至最近存在的父目录，且不触发自提权，响应 <30ms）。
- **Yazi 原生插件**（`~/.config/yazi/plugins/zfs-tm.yazi/main.lua`）：
  - `[` / `]`：原地向更早 / 更新快照穿越（`LIVE ↔ HEAD ↔ HEAD~1 ...`）
  - `g L`：一键回到 `LIVE` 对应目录
  - `T`：临时隐藏 Yazi 唤起完整 `lazyzfs --cwd-file`，选定时间点退出后 Yazi 自动 `cd` 过去
  - **顶栏实时徽章**：通过纯 Lua 匹配 `/.zfs/snapshot/<snap>` 在 `Header.RIGHT` 实时展示 `⏱ @<snap>`，回到 LIVE 或走出 ZFS 自动隐藏，零性能开销。
