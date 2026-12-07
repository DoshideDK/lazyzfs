# AGENTS.md — lazyzfs 开发规范与并行协作契约

## 1. 项目概览

`lazyzfs` 是面向 **TrueNAS SCALE (Linux amd64)** 等 OpenZFS 环境的终端交互工具（Go + Bubble Tea），将 ZFS 快照能力下沉到文件/目录粒度。

核心文档：
- `docs/ARCHITECTURE.md` — 架构与无 ZFS 沙盒测试策略
- `docs/KEYBINDINGS.md` — 语义化可配置快捷键设计
- `docs/ROADMAP.md` — 里程碑规划

## 2. 强约束（所有 Agent 必须遵守）

1. **严禁操作或调试 TrueNAS（验收前主动部署二进制）**：当改动完成、本地测试通过并需要用户实机验收时，**主动执行 `make deploy`** 将编译产物同步到 TrueNAS；但**严禁**通过 `ssh truenas` 或其他方式在 TrueNAS 上执行任何查询、调试、运行程序或操作数据的行为。所有测试仅在本地完成，实机验收一律由用户自行执行。
2. **自主管理 Git**：本仓库由 Agent 自主管理 Git 状态与提交（覆盖全局规约中“默认不执行 git”的限制）。完成一项功能、修复或文档更新并通过 `go test -race ./...` 后，应按 Conventional Commits 规范主动整理并提交原子化 commit；不得执行破坏性历史改写（如 `git push --force`、`git reset --hard`）。
3. **严禁越界修改文件**：每个 subagent 只能创建/修改任务书明确分配给自己的文件，**禁止修改 `go.mod`、`go.sum`、`internal/core/types.go`、`internal/config/*`、`internal/backend/backend.go` 及其他 subagent 的文件**。
4. **快捷键零硬编码**：TUI 代码禁止直接写死 `case "r":`、`case "y":` 来分发业务动作。必须通过 `cfg.Keymap.Resolve(seq, scopes...)` 映射为 `config.ActionID`；Help Bar 与 `?` 帮助窗必须通过 `cfg.Keymap.HelpItems(...)` 动态渲染。
5. **跨环境可测性**：当前开发机无 ZFS 环境，所有测试必须基于 `backend.MockBackend` 或纯内存 fixture，确保 `go test -race ./...` 在无 ZFS 的 Linux 机器上 100% 通过。
6. **静默安全与错误包装**：所有错误使用 `fmt.Errorf("...: %w", err)` 包装；不吞掉 `context.Canceled` 以外的错误。
7. **命名与代码风格**：遵循标准 `gofmt`，简洁清晰，避免过度抽象。
8. **文档同步维护**：每次新增或修改功能、CLI 子命令、快捷键、配置项或架构边界时，必须同步更新 `README.md` 及 `docs/` 下的对应文档，保持文档与代码一致。
9. **本地优先**：明确能从本地项目代码或配置直接收敛的问题，不做网页搜索、翻二进制、依赖项源码等排查。

## 3. 模块边界与接口契约

- `internal/config`：配置与 Keymap 引擎（已冻结，只读）。
- `internal/backend`：
  - `backend.go`：接口与错误定义（已冻结，只读）。
  - `mock.go`：本地硬链接 COW 沙盒实现（已就绪）。
  - `real.go`：TrueNAS SCALE / OpenZFS CLI 实现。
- `internal/core`：
  - `types.go`：跨模块共享数据结构与 `Engine` 接口（已冻结，只读）。
  - `context.go`：Live ↔ `.zfs/snapshot` 路径解析与 `HEAD~N` 映射。
  - `history.go`：并发 `lstat` 扫描与单文件/目录变更去重。
  - `diff.go`：目录变更（`zfs diff` 优先 + walk 降级）与文件 diff 渲染（内置 unified diff + `delta`/`difft`）。
  - `restore.go`：`rsync` 封装（Soft/Hard/Dry-run + Pre-restore 自动快照）。
- `internal/tui`：Bubble Tea 多面板应用（依赖 `core.Engine` 接口与 `config.Config`，不直接依赖 `RealBackend`）。
