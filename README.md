# LanOffice

**Zero-cloud, Apache-2.0 LAN Collaborative Office & Artifacts Workspace — installable as an AI Agent Skill.**

LanOffice 把三套能力融合成一个 **10 MB 纯 Go 单二进制局域网服务**（零云端、零 Docker、零 Electron），让你和同局域网的同事在浏览器里直接协作**严肃版式 Office 文件**与**轻协作工坊（Artifacts 7 件套）**：

1. **严肃版式 Office（基于 Apache-2.0 [GenOffice](https://github.com/genspark-ai/genoffice) 纯浏览器渲染器）**
   - **Strict Docs (`.docx`)**：公文红头双线、中文多级编号、四角裁切标记、动态页码、复杂合并表、百条级红线修订与批注气泡，支持 `paragraph-patch` 字节级无损写回 + 自动历史版本快照。
   - **Strict PDF (`.pdf`)**：纯浏览器 `pdfjs-dist` + `pdf-lib` 阅读、缩略图、检索与批注。
   - **Strict Slides (`.pptx`) & Sheets (`.xlsx`)**：预留纯 Web 渲染器与可选无头 RPC 桥接，同时内置纯 Go 轻幻灯片（16:9 PPTX 直出）与 85+ 公式表格（XLSX 直出）。
2. **轻协作工坊（Artifacts Studio 7 件套 · `pkg/artifacts`）**
   - 100% 自研纯 Go（总计 < 900 KB，零 Node 依赖）：轻文档、85+ 公式表格、轻幻灯片、无限设计画布（原生 HTML5/CSS3/JS + 点选元素批注）、无限白板、设计系统、双栏验收器。
3. **局域网实时协作底座（`pkg/lanhub`）**
   - 30Hz 彩色具名实时光标（`小人名`）、AI Agent 协同轨迹胶囊（`✦ AI Agent`）、局域网实时批注、保存后一键同步广播，以及局域网 IPv4 自动探测（已兼容纯 HTTP 局域网非安全上下文）。

---

## 🤖 让你的 AI Agent 自动安装与使用（推荐）

如果你正在使用 **Claude Code、Codex、OpenCode、Antigravity、Agent Lite** 等支持 Skill 的 AI Agent，直接把下面这句话发给你的 Agent 即可：

> 请安装并使用 https://github.com/ZunbaRan/lanoffice ：按仓库 README 和 `SKILL.md` 完成本地构建安装，启动局域网协作服务，并把局域网访问链接发给我。

### 方式 A：通过 Skills CLI 安装 Skill 元数据
```bash
npx skills add ZunbaRan/lanoffice
```

### 方式 B：Agent / 用户全自动一键安装脚本（macOS / Linux）
> **前置要求**：`git`、`go >= 1.25`、`node >= 22`（仅首次构建 GenOffice 前端静态包时需要 Node；运行服务时**零 Node、零 Electron、零 Docker**）。

```bash
# 1. 拉取仓库到本机固定目录
git clone https://github.com/ZunbaRan/lanoffice.git ~/.lanoffice-src
cd ~/.lanoffice-src

# 2. 编译纯 Go 单二进制 CLI（含 Artifacts 7 件套 + 局域网协作底座 + Office API）
./scripts/build.sh

# 3. 从上游 Apache-2.0 GenOffice 一键构建纯浏览器前端包（不下载 Electron 二进制）
./scripts/build-office.sh

# 4. 安装可执行文件与 Skill 描述文件到用户目录（供任意 AI Agent 自动发现）
mkdir -p ~/.local/bin ~/.agents/skills/lanoffice ~/.lanoffice
ln -sf ~/.lanoffice-src/bin/lanoffice ~/.local/bin/lanoffice
rm -rf ~/.lanoffice/office-dist && ln -sf ~/.lanoffice-src/web/office-dist ~/.lanoffice/office-dist
cp ~/.lanoffice-src/SKILL.md ~/.agents/skills/lanoffice/SKILL.md

# 验证安装成功
~/.local/bin/lanoffice version
```

> 若仅需轻协作工坊（Artifacts 7 件套 + 局域网协作）或想先极速体验，可跳过第 3 步；需要严肃 `.docx` / `.pdf` 渲染时随时执行 `./scripts/build-office.sh` 即可。

---

## 🚀 启动与局域网协作

```bash
# 启动统一局域网工作台（默认自动对接本机 OpenCode/Lawrence 服务 127.0.0.1:4096，隐藏原生 Genspark 侧栏）
lanoffice serve --port 7890 --dir ./workspace --name "主办人" --agent-name "Lawrence"

# 如需允许同局域网可信同事直接触发本机 Agent（默认由主办人点击批准）
lanoffice serve --port 7890 --dir ./workspace --agent-adapter opencode --opencode-url http://127.0.0.1:4096 --agent-allow-lan
```

启动后终端会直接打印本机地址与局域网分享地址：

```text
  LanOffice 0.1.0 is running!
  ───────────────────────────────────────────────
  Local Workspace : http://127.0.0.1:7890
  LAN Share URL   : http://192.168.x.x:7890
  Workspace Dir   : /path/to/workspace
  GenOffice Dist  : .../web/office-dist (map[docs:true pdf:true sheets:true slides:true])
  ───────────────────────────────────────────────
```

同局域网同事只需在浏览器打开 `http://192.168.x.x:7890`（无需装任何客户端、无需账号），即可实时看到彩色具名光标、共同审阅批注，并直接编辑保存。

---

## 🧰 CLI 与 Agent 常用命令

```bash
# 查看运行状态、局域网 IP、在线房间与已就绪编辑器（JSON 输出，适合 Agent 解析）
lanoffice status --server http://127.0.0.1:7890

# 将本机任意 Word / PDF / PPT / Excel 导入或原地挂载到局域网工作区并打印直达分享链接
lanoffice open --in-place /path/to/contract.docx --dir "$(pwd)" --author "法务评审"

# 三层渐进式文档变更同步（适合外部 OpenCode / Agent 会话零浪费上下文读取浏览器端改动）
lanoffice check /path/to/contract.docx --reader main
lanoffice delta /path/to/contract.docx --reader main --scope all --mark-read
lanoffice inspect /path/to/contract.docx --query "1.2"

# 新建严肃 Office 文件或 Artifacts 轻协作项目
lanoffice new docx "2026年度合作框架协议"
lanoffice new pdf "评审文档"
lanoffice new whiteboard "系统架构头脑风暴"
lanoffice new design "移动端首页原型"
lanoffice new sheet "Q3预算与排期测算"
lanoffice new slide "技术方案评审"
lanoffice new doc "项目需求文档"

# 列出当前所有文件、Artifacts 项目及在线人数
lanoffice list

# 让 AI Agent 在局域网房间里广播可见的紫色协同轨迹与动作提示
lanoffice agent-act --room office-<file_id> --actor "✦ AI 法务助手" --summary "已核对违约金修订条款"
```

---

## 📂 目录结构

```text
lanoffice/
├── cmd/lanoffice/         # 纯 Go 单二进制 CLI 与统一 HTTP/WS 路由入口
├── pkg/lanhub/            # 局域网实时协作底座（30Hz 光标、Hermite 插值、房间 WS、UDP 发现）
├── pkg/artifacts/         # 自研纯 Go 7 件套 Artifacts Studio（< 900 KB）
├── pkg/office/            # 严肃 Office 存储、历史快照、零 Electron 浏览器桥接与局域网叠加层
├── web/hub/               # 内嵌于 Go 二进制的统一工作台首页
├── web/office-dist/       # 由 scripts/build-office.sh 构建的 GenOffice 纯前端静态包（git 忽略）
├── office-bridge/         # 可选的无头 RPC 桥接说明（用于 Slides / Sheets 复杂会话）
├── skills/lanoffice/      # 标准 Agent Skill 清单（供 npx skills add 识别）
├── scripts/               # build.sh（构建 Go 二进制）与 build-office.sh（构建 GenOffice 前端）
└── docs/
    ├── ENGINE_BENCHMARK.md          # 9 款开源严肃 Office 引擎实测选型基线
    ├── benchmark/strict-word/       # 可复现的复杂中文 .docx 压测件与生成脚本
    └── TODO.md                      # 后续待办（零账号四层身份体系、Yjs 同屏同时打字等）
```

---

## 📚 相关文档

- **待办与路线图**（含零账号四层身份与权限设计、Yjs CRDT 同时打字计划）：[docs/TODO.md](docs/TODO.md)
- **开源 Office 引擎实测选型报告**（9 款引擎跨两轮对比）：[docs/ENGINE_BENCHMARK.md](docs/ENGINE_BENCHMARK.md)
- **Agent Skill 使用契约**：[SKILL.md](SKILL.md)

---

## ⚖️ 协议与开源合规（Apache-2.0）

本项目基于 **Apache License 2.0** 开源（见 [LICENSE](LICENSE)），定位为用户自主部署与安装的本地局域网工具与 Agent Skill 依赖，不捆绑任何云端账号或商业化服务。

完整上游项目归属与改动说明见 [NOTICE](NOTICE)（致谢 [genspark-ai/genoffice](https://github.com/genspark-ai/genoffice) 与 [ZunbaRan/agent-lite](https://github.com/ZunbaRan/agent-lite)）。
