# 快捷键设计与配置规范

## 1. 设计原则（吸取 Lazygit 的教训）

Lazygit 的快捷键虽然高效，但存在两个经典痛点：
1. 按键与具体逻辑耦合较紧，部分按键散落硬编码，用户改键容易漏改或冲突。
2. 快捷键缺乏统一语义分组，记忆成本高，且底部提示栏经常与实际自定义配置脱节。

`lazyzfs` 从第一天起贯彻以下 4 条原则：

1. **Action 与 Key 彻底解耦**：业务代码永远不判断 `"r"` 或 `"ctrl+d"`，只响应语义化的 `ActionID`（如 `action.Restore`、`action.OpenExplorer`）。
2. **Scope（作用域）分层**：区分 `global`（全局）、`snapshots`（快照面板）、`files`（文件面板）、`preview`（预览面板）、`history`（单文件历史视图）、`modal`（弹窗）。同键在不同 Scope 下互不冲突，同 Scope 内若冲突则在启动时给出明确告警。
3. **单一数据源（Single Source of Truth）**：
   - 底部状态栏的快捷键提示、按 `?` 弹出的快捷键速查表，**全部由解析后的 Keymap 动态生成**，零硬编码。
4. **完全可配置 & 局部覆盖**：
   - 配置文件位于 `$XDG_CONFIG_HOME/lazyzfs/config.toml`（默认 `~/.config/lazyzfs/config.toml`）。
   - 用户只需覆盖想改的几个键，未配置的键自动继承默认值；设为 `[]` 可显式禁用某个快捷键。
   - 支持单键绑定多个别名（如 `["j", "down"]`）以及多键序列（如 `["g g"]` 跳到顶部）。

---

## 2. 默认语义化快捷键表

设计遵循 Vim 导航直觉 + 英文首字母语义，尽量保持单键直达、危险操作二次确认（或大写区分）：

### 2.1 Global（全局）

| ActionID | 默认按键 | 语义说明 |
| :--- | :--- | :--- |
| `global.quit` | `q`, `ctrl+c` | 退出 TUI（弹窗内优先关闭弹窗；`ztm` 下不改 shell 目录） |
| `global.quit_cd` | `Q` | 退出并 `cd` 到当前选中目录（`ztm` 左右窗格通用） |
| `global.help` | `?` | 打开/关闭快捷键速查弹窗 |
| `global.focus_next` | `tab`, `l`, `right` | 切换到下一个面板 |
| `global.focus_prev` | `shift+tab`, `h`, `left` | 切换到上一个面板 |
| `global.focus_snapshots` | `1` | 直接聚焦 Snapshots 面板 |
| `global.focus_files` | `2` | 直接聚焦 Changed Files 面板 |
| `global.focus_preview` | `3` | 直接聚焦 Preview/Diff 面板 |
| `global.refresh` | `R` | 重新扫描快照与当前状态 |
| `global.search` | `/` | 在当前面板内过滤/搜索 |
| `global.cancel` | `esc` | 清除搜索 / 取消选中 / 关闭弹窗 |

### 2.2 List Navigation（通用列表导航，各列表面板继承）

| ActionID | 默认按键 | 语义说明 |
| :--- | :--- | :--- |
| `nav.down` | `j`, `down` | 向下移动 |
| `nav.up` | `k`, `up` | 向上移动 |
| `nav.top` | `g g`, `home` | 跳到列表顶部 |
| `nav.bottom` | `G`, `end` | 跳到列表底部 |
| `nav.page_down` | `ctrl+d`, `pgdown` | 向下翻半页 |
| `nav.page_up` | `ctrl+u`, `pgup` | 向上翻半页 |

### 2.3 Snapshots 面板（时间轴操作）

| ActionID | 默认按键 | 语义说明 |
| :--- | :--- | :--- |
| `snap.commit` | `c` | **C**ommit：创建新快照（对应 `zcommit`） |
| `snap.drop` | `D` | **D**rop：删除选中快照（大写防误触，带确认窗） |
| `snap.pin_base` | `space` | 固定/取消固定基准快照（用于 `A ↔ B` 对比，默认对比 Live） |
| `snap.toggle_changed_only` | `f` | **F**ilter：切换“仅看当前路径有变化的快照 / 全部快照” |
| `snap.open_explorer` | `y` | **Y**azi：在外部文件管理器打开选中快照对应目录 |
| `snap.open_shell` | `S` | **S**hell：进入选中快照目录的子 Shell |
| `snap.restore_dir` | `r` | **R**estore：恢复当前目录到选中快照（弹出 Soft/Hard/Dry-run 窗） |

### 2.4 Changed Files / File Tree 面板

| ActionID | 默认按键 | 语义说明 |
| :--- | :--- | :--- |
| `file.history` | `H` | **H**istory：进入选中文件/目录的单体历史视图（GitHub History） |
| `file.restore` | `r` | **R**estore：恢复选中文件/目录（弹出确认窗） |
| `file.open_difftool` | `e` | **E**dit/Merge：用 `nvim -d` 打开快照与 Live 交互合并 |
| `file.open_explorer` | `y` | **Y**azi：在快照目录定位该文件/目录 |
| `file.toggle_tree` | `t` | **T**ree：在“仅变更文件列表”与“完整目录树”间切换 |
| `file.enter` | `enter` | 展开/折叠目录，或聚焦右侧预览 |

### 2.5 Preview / Diff 面板

| ActionID | 默认按键 | 语义说明 |
| :--- | :--- | :--- |
| `preview.toggle_mode` | `v` | **V**iew：在 `Diff 视图` 与 `快照原文视图` 间切换 |
| `preview.toggle_base` | `b` | **B**ase：在 `对比 Live` 与 `对比上一版` 间切换（历史视图极有用） |
| `preview.scroll_left` | `[` | 向左水平滚动（长行 diff） |
| `preview.scroll_right` | `]` | 向右水平滚动 |
| `preview.fullscreen` | `z` | **Z**oom：全屏/还原预览面板 |

### 2.6 鼠标交互（默认启用，可通过 `[ui] mouse = false` 关闭）

- **左键单击**：点击任意面板即可切换焦点并直接选中对应快照 / 文件 / 历史版本行；Time Machine 侧边栏点击快照行立即同步右侧 Yazi。
- **左键双击**：
  - Files 面板（树模式）双击目录 / `..` 展开或返回上级；变更列表双击文件聚焦预览。
  - Preview 面板顶边双击切换全屏缩放。
  - Time Machine 侧边栏双击快照行将焦点切至右侧 Yazi。
- **悬停滚轮（Hover-to-Scroll）**：鼠标停在任意面板上滚动滚轮即可直接滚动该面板（无需先点击切焦点）；Preview 面板支持 `Shift + 滚轮` 或横向滚轮水平滚动。
- **弹窗交互**：Help 弹窗支持滚轮滚动；Drop / Restore 弹窗支持直接点击选项行和按钮；点击弹窗外部空白处可关闭弹窗。

---

## 3. TOML 配置文件示例

`~/.config/lazyzfs/config.toml`：

```toml
[tools]
# 外部文件管理器（支持模板变量 {{.Path}}）
explorer = ["yazi", "{{.Path}}"]
# 交互式合并工具（支持 {{.SnapPath}} 和 {{.LivePath}}）
difftool = ["nvim", "-d", "-R", "{{.SnapPath}}", "{{.LivePath}}"]
# Diff 渲染器：auto（自动检测 delta/difft，否则用内置）| builtin | delta | difft
diff_renderer = "auto"

[restore]
default_mode = "soft"          # soft | hard
auto_snapshot_before = true    # 恢复前自动打安全快照
snapshot_prefix = "pre-restore_"

[ui]
show_help_bar = true
mouse = true
date_format = "2006-01-02 15:04"

# 快捷键覆写：只需写你想修改的 Action，其余自动继承默认值
[keybindings.global]
quit = ["q", "ctrl+c"]

[keybindings.snapshots]
open_explorer = ["y", "o"]     # 同时支持 y 和 o 打开 yazi
drop = ["x"]                   # 改成 x 删除快照
open_shell = []                # 留空数组表示禁用该快捷键

[keybindings.files]
open_difftool = ["e", "m"]
```

---

## 4. 实现细节：Keymap 引擎设计

1. **强类型 Action 枚举 + 元数据注册表**：
   每个 `ActionID` 注册时自带 `Scope`、`DefaultKeys`、`ShortDesc`（底部状态栏用，2-3 词）、`LongDesc`（`?` 帮助窗用）和 `Priority`（状态栏宽度不足时按优先级折叠显示）。
2. **多键序列支持（Chord / Leader）**：
   维护一个轻量 `pendingKeys` 缓冲（带 500ms 超时），天然支持 `g g` 或用户自定义的 `<space> r` 风格前缀快捷键。
3. **启动校验与友好报错**：
   加载 `config.toml` 时自动检查：
   - 未知的 `ActionID`（提示拼写错误，防止配置静默失效）。
   - 同一 `Scope` 下的按键冲突（明确报出哪两个 Action 冲突）。
4. **配置导出命令**：
   提供 `lazyzfs --print-default-config`，用户可直接重定向生成带注释的完整配置模板：
   ```bash
   lazyzfs --print-default-config > ~/.config/lazyzfs/config.toml
   ```
