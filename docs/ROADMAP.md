# 开发拆解与里程碑计划 (Roadmap)

本项目采用增量交付方式，每个 Milestone 结束时都必须有可运行产物和对应的自动化测试通过（在无 ZFS 环境下通过 `MockBackend` 完整验证）。

---

## Milestone 0：工程骨架与基础设施 ✅
**目标**：初始化 Go 模块、配置与 Keymap 引擎、`Backend` 抽象与无 ZFS 沙盒环境。

- [x] 初始化 `go.mod` 与目录结构
- [x] 实现 `internal/config`：TOML 配置加载、`--print-default-config`、强类型 Action 注册表、Keymap 解析与冲突检测
- [x] 定义 `internal/backend.Backend` 接口
- [x] 实现 `internal/backend.MockBackend`（支持本地目录 + 硬链接模拟 ZFS COW）及 `demo` 沙盒生成器
- [x] **验收标准**：`go test ./internal/config/... ./internal/backend/...` 全绿

---

## Milestone 1：Core 核心引擎（替代 `zfs.zsh` 底层能力） ✅
**目标**：把路径解析、历史去重、差异对比、安全恢复全部做扎实并通过集成测试。

- [x] `internal/core/context.go`：Live ↔ `.zfs/snapshot` 归一化、路径清理、按路径过滤的 `HEAD~N` 解析
- [x] `internal/core/history.go`：并发 `lstat` 扫描 + `(Ino, Mtime, Size)` 折叠去重，生成单文件/目录版本时间线
- [x] `internal/core/diff.go`：
  - `Backend.DiffSnapshots` 快路径
  - 无权限时的并发目录树 walk 降级路径
  - 内置 unified diff 渲染 + `delta`/`difft` 外部渲染适配
- [x] `internal/core/restore.go`：
  - `rsync` 参数构建（Soft / Hard / Dry-run）
  - 恢复前自动打 `@pre-restore_<ts>` 快照逻辑
- [x] `internal/backend/real.go`：真实 `findmnt` / `zfs` CLI 封装（含 `zfs diff` 特殊字符转义解析器 + fixture 单测）
- [x] **验收标准**：在 `MockBackend` 真实临时目录上跑通 `lstat` 去重、真实 `rsync` 恢复（Soft/Hard/Dry-run）和自动安全快照测试

---

## Milestone 2：TUI MVP（Workspace 视图 + 外部工具接力） ✅
**目标**：跑起可用的三栏 TUI，支持 `lazyzfs --mock <dir>` 实时交互体验。

- [x] `internal/tui/app.go`：Bubble Tea 顶层状态机、异步命令调度与 `context.WithCancel` 防抖
- [x] Workspace 三栏自适应布局（Snapshots / Changed Files / Preview Diff）
- [x] 动态底部 Help Bar + `?` 快捷键速查弹窗（完全由 Keymap 驱动）
- [x] `internal/tui/exec.go`：`tea.ExecProcess` 接力唤起 `yazi`、`nvim -d`、`$SHELL`
- [x] `Restore` 确认弹窗（切换 Soft/Hard、切换 Auto-snapshot、一键预览 Dry-run 输出、执行恢复）
- [x] **验收标准**：
  - TUI 状态机按键流自动化测试通过
  - `lazyzfs --mock` 手工实测：浏览快照、看彩色 diff、按 `y` 进 `yazi` 退出无缝返回、按 `r` 触发 dry-run 并成功恢复文件

---

## Milestone 3：GitHub History 视图 + 快照生命周期管理 ✅
**目标**：补齐单文件历史视角和完整快照增删、双快照对比能力。

- [x] File History 视图（`lazyzfs path/to/file` 直达，或 Workspace 按 `H` 切换）
- [x] `Base` 切换（`对比 Live` ↔ `对比上一版`）
- [x] `Commit` 弹窗（自定义快照名、非法字符清洗、重名提示）与 `Drop` 二次确认弹窗
- [x] 快照面板 `[space]` 固定 Base 快照，支持任意两快照 `A ↔ B` 对比
- [x] 文件面板 `[t]` 切换“仅变更列表”与“完整目录树”、`/` 实时搜索过滤
- [x] **验收标准**：全链路状态机测试 + 无 ZFS 沙盒手工回归通过

---

## Milestone 4：打磨、完整 CLI 移植与 Zsh 集成 ✅
**目标**：完善边界场景、权限接力、Shell 集成与全套 `zfs.zsh` CLI 替代。

- [x] Files 面板 `[t]` 完整快照目录树浏览（进入子目录/`..`/支持直接看历史、恢复与 yazi 打开）
- [x] 权限不足友好提示（引导 `zfs allow`）与 Commit/Drop/Restore 的交互式 `sudo` 终端接力
- [x] Shell Wrapper 集成（`--cwd-file` + `lazyzfs init zsh` 生成 `zt`/`zsnap`/`zwd`/`zl`/`zr`/`zcommit`/`zdrop`/`zlog`/`zdiff` 及全套 zsh 补全）
- [x] 完整 CLI 子命令移植（`internal/cli` 覆盖 `log`/`history`/`diff`/`restore`/`commit`/`drop`/`path`/`complete-snaps`/`init zsh`）
