# LanOffice 待办与演进路线（TODO & Roadmap）

本文档记录 `LanOffice` 独立开源项目的待办设计项，按优先级排序，便于后续迭代与接入 `agent-lite` 模组时逐项落地。

---

## P0 · 零账号四层身份与审阅权限设计（下个版本优先实装）

目标：**不引入登录注册与数据库**，同时让局域网多人协作中的 Word 原件修订作者（`w:author`）、批注作者、历史版本审计与多人光标全部真实可追溯。

- [ ] **1. 首次进入轻确认（全站共用一份身份）**
  - 主办人（本机 `127.0.0.1` / `localhost`）：自动读取 OS 用户名 / `git config user.name` / `--name` 启动参数，免弹窗，并带「主办人」标识。
  - 局域网成员（首次访问 `http://<lan-ip>:<port>`）：弹出 3 秒极简卡片：
    - 必填：显示名（如 `陈律师`、`林商务`）
    - 可选：角色/阵营标签（如 `法务`、`买方律师`、`财务`）
    - 自动生成持久 `client_id`（存 Cookie + `localStorage`），跨 Hub / GenOffice 四件套 / Artifacts 7 件套全局共享，固定分配个人光标颜色与姓名缩写头像。
  - 支持链接预填参数 `?user=林商务`，支持随时无刷新改名。
- [ ] **2. 一处身份打通四类真实落盘字段**
  - GenOffice Docs：通过 `window.desktop.getAuthorName()` + `onAuthorNameChanged` 实时同步到 Word 原生 `<w:ins w:author="...">` / `<w:del>` / `<w:comment>`。
  - GenOffice PDF：通过 `window.pdfApi.getUsername()` + `onUsernameChanged` 同步到 PDF 批注作者。
  - Artifacts 7 件套与局域网实时批注：共用同一 Cookie/身份对象，切换编辑器不重复询问。
  - 历史快照审计（`.lanoffice/history/`）：记录 `name + client_id + LAN IP 尾号`（如 `小王 · .42`），同名也可区分。
- [ ] **3. 人类与 AI Agent 身份明确分层**
  - 人类成员：彩色具名光标 + 纯姓名（如 `陈律师`）。
  - AI Agent（Skill / CLI / MCP）：固定带 `author_kind: "agent"` + 归属人，写作 `✦ AI助手（陈律师）`，画面上显示 SeedIris 紫色轨迹胶囊，写入 Word 修订痕时与真人法务意见一目了然区分。
- [ ] **4. 两档轻量分享链接**
  - 默认：**协同编辑链接**（局域网内部改稿与保存）。
  - 可选：**仅审阅/批注链接**（发给外部评审或领导，禁止覆盖原正文，仅允许添加批注与查看修订）。

---

## P1 · 深度局域网实时协同增强

- [ ] **GenOffice Docs 接入 Yjs（`y-prosemirror`）同屏毫秒级同时打字**
  - 在 `pkg/lanhub` 的房间 WebSocket 中增加轻量级 Yjs 二进制更新帧透传（纯 Go 透传字节流，无需重服务端解析 CRDT）。
  - 在 GenOffice Docs（底层为 TipTap v3 / ProseMirror）构建时挂载 `@tiptap/extension-collaboration`，实现多人同时打字防冲突，保存时依然通过 GenOffice 原生 `paragraph-patch` 字节级无损写回 `.docx`。
- [ ] **GenOffice Slides / Sheets 无头 RPC 桥接（`office-bridge/`）**
  - 封装零 Electron 的轻量化 `office-bridge` 启动脚本，挂载 GenOffice 的 `slides-main` 与 Apache-2.0 Rust `xlsx-sidecar`（`ironcalc` + `calamine`），让复杂 `.pptx` / `.xlsx` 原件也能直接走完整会话编辑与落盘。
- [ ] **自动多机局域网发现 UI**
  - 在 Hub 顶栏展示 `lanhub` UDP 广播（`19822`）发现的同网段其他 LanOffice 实例。

---

## P2 · 分发体验与生态集成

- [ ] **GitHub Releases 预编译全平台单二进制 + 预打包 `office-dist.tar.gz`**
  - 提供 `macOS arm64/x64`、`Linux x64/arm64`、`Windows x64` 一键下载包，让用户与 Agent 安装时无需本地装 Go / Node 也能 10 秒跑起来。
- [ ] **作为独立 Module 接入 `agent-lite`**
  - 在独立项目实测稳定后，遵循 Apache-2.0 协议与 `NOTICE` 归属声明，封装为 `agent-lite` 的可选严肃办公 Module（通过 `agent-lite` 的 LAN SPI 与模型 Broker 协作）。
- [ ] **定期严肃 Office 引擎复测**
  - 每 1–3 个月使用 [docs/benchmark/strict-word/complex_torture_test.docx](benchmark/strict-word/complex_torture_test.docx) 复测 GenOffice、WordCraft（关注 WASM 嵌入成熟度）、VibeOffice 与 EigenPal，更新 [docs/ENGINE_BENCHMARK.md](ENGINE_BENCHMARK.md)。
