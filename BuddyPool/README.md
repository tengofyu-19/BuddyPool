# BuddyPool (泳池网关)

<div align="center">

**腾讯 WorkBuddy 多账号池化管理与高可用 OpenAI 兼容网关**

[![Go Version](https://img.shields.io/badge/Go-1.27%2B-00ADD8?logo=go)](https://golang.org)
[![Platform](https://img.shields.io/badge/Platform-Windows%20%7C%20Linux%20%7C%20macOS-blue)](#-%E9%80%82%E9%85%8D%E7%B3%BB%E7%BB%9F%E4%B8%8E%E8%BF%90%E8%A1%8C%E7%8E%AF%E5%A2%83-supported-environments)
[![Protocol](https://img.shields.io/badge/API-OpenAI%20Compatible-green)](https://platform.openai.com/docs/api-reference)
[![License](https://img.shields.io/badge/License-MIT-purple.svg)](LICENSE)
[![Version](https://img.shields.io/badge/Version-v1.6.1-orange)](#-%E6%A0%B8%E5%BF%83%E5%8A%9F%E8%83%BD%E4%BA%AE%E7%82%B9-core-features)

</div>

---

## 📖 项目简介 (Overview)

**BuddyPool** 是专为腾讯 **WorkBuddy**（原 CodeBuddy，全面支持国内版 `workbuddy.cn` 与国际版 `workbuddy.ai`）生态打造的一体化多账号池化管理与 OpenAI 协议兼容代理网关。

在日常 AI 辅助编程中，单个 WorkBuddy 账号常面临每日免费额度有限、活动积分分散、多设备/多工具并发受限等痛点。BuddyPool 通过自研的账号托管引擎、两阶段原子账本以及深度加固的 OpenAI 协议转换层，将多个账号整合为统一的高可用弹性额度池，并内置现代化可视化控制台，开箱即用。

开发者可将 BuddyPool 分配的 API Key（或 **大 API Key / Master Key**）直接接入 **DeepSeek Harness (DSH)**、**Claude Code**、**Cursor**、**Cherry Studio**、**NextChat**、**OpenCode** 或任意原生 OpenAI SDK。

---

## 💻 适配系统与运行环境 (Supported Environments)

BuddyPool 采用纯 Go 语言编写，内嵌无 CGO 依赖的纯 Go SQLite 引擎（`modernc.org/sqlite`）与静态前端资源（`go:embed`），**单二进制文件即可完整运行**，无需额外安装 Node.js、Python、Redis、Nginx 或外部数据库。

### 1. 支持的操作系统

| 操作系统 | 推荐版本与架构 | 适配特性说明 |
| :--- | :--- | :--- |
| **Windows** *(原生深度适配)* | Windows 10 / 11 / Server 2016+ (`amd64`) | • **单文件开箱即用**：运行 `buddypool.exe` 自动创建默认配置与数据库并启动控制台<br>• **本机客户端自动探测**：自动定位并安全解密本机 WorkBuddy 客户端登录凭据，免抓包一键导入<br>• **系统级凭据加密**：优先使用 Windows 原生 **DPAPI** 加密存储账号令牌，与当前系统用户物理绑定 |
| **Linux** | Ubuntu 18.04+, Debian 10+, CentOS 7+, Alpine (`amd64 / arm64`) | • **零依赖静态部署**：支持 `CGO_ENABLED=0` 静态编译，适合云服务器 / VPS 通过 `systemd` 或 `nohup` 长期运行<br>• **跨平台加密兜底**：自动启用 **AES-256-GCM** 对敏感认证凭据加密落盘 |
| **macOS** | macOS 11.0+ (`Intel amd64 / Apple Silicon arm64`) | • 原生支持跨架构编译与本地轻量化运行 |

### 2. 兼容的客户端与开发生态

- 🤖 **DeepSeek Harness (DSH)** / **Claude Code**：全面兼容流式与非流式工具调用（`tool_calls`）及多轮工具结果回传（第二跳闭环）。
- 💻 **Cursor**：支持通过 Override Base URL 无缝接入 Chat 与 Agent 模式。
- 🍒 **Cherry Studio** / **NextChat** / **LobeChat**：支持自动拉取上游可用模型列表并进行透明代理。
- ⚡ **OpenCode**：支持导入 OpenCode 生态密钥（如 `oc_sk_...` 前缀）并自动标注。
- 🐍 **主流开发 SDK**：Python (`openai`)、Node.js (`openai`)、Go、LangChain、cURL 等。

---

## 🌟 核心功能亮点 (Core Features)

### 1. 系统总览与全量统计仪表盘
- **当前总额度实时联动**：聚合所有纳管健康账号的实时剩余可用积分；执行手动/批量签到后自动失效旧缓存并即时刷新总额度。
- **今日 & 本周 Token 统计**：按本地时区（默认 `Asia/Shanghai`）精确统计 **今日消耗 Token**（00:00 至今）与 **本周消耗 Token**（自然周周一至今）。
- **全量累计消费积分与成功率**：精准结算并持久化流式/非流式请求的积分消耗，杜绝统计遗漏或归零问题，实时呈现分流成功率与请求审计明细。

### 2. 多账号托管与国内/国际版精细区分
- **三种零抓包接入方式**：
  1. **本机客户端一键探测**（Windows）：自动扫描本机 WorkBuddy 桌面客户端会话并安全导入（支持多账号同时识别）。
  2. **官方二维码扫码登录**：控制台内直接拉起官方 OAuth 二维码并轮询状态，扫码确认即自动入库。
  3. **手机号验证码 / 手动 Token 导入**：支持直连验证登录与自定义凭据导入。
- **版本视觉区分与安全操作**：
  - 🇨🇳 **国内版 (`workbuddy.cn`)**：专属橙色扫光标识，支持每日签到活动。
  - 🌐 **国际版 (`workbuddy.ai`)**：专属紫色扫光标识，清晰提示官方未开放签到活动。
  - 支持在编辑弹窗中修改账号备注、将高危「删除账号」收纳进编辑弹窗二次确认，防止误触。

### 3. OpenAI 协议严格对齐与 `tool_calls` 深度加固
- **原生真实上游模型支持**：彻底剔除无效占位名称，直通 WorkBuddy 上游真实可用模型：
  - `deepseek-v4.1-flash`、`deepseek-v4-pro`
  - `hy4flash`、`hy4std`
  - `glm-5.3-flash`、`glm-5.3`、`glm-5.2`
  - `kimi-k3.1-pro`、`kimi-k2.8-preview`
  - `minimax-m3.1-flash`、`space-bunny`、`step-5-preview`、`mimo-v2.6-pro`
- **`tool_calls` 流式/非流式清洗器 (`Sanitizer`)**：
  - 自动生成并绑定合法非空 `call_<id>`，过滤残缺空壳或幽灵 `tool_calls` 元素，防止后续分片空 `id` 覆盖状态。
  - 严格保留仅含空格、换行或单个标点符号的 `arguments` 增量分片，保证 JSON 参数拼接零丢失。
  - 严格对齐 OpenAI SSE 规范：中间帧 `"finish_reason": null`、结束尾帧 `"delta": {}`、`usage` 字段洁净无干扰，确保客户端工具调用多轮闭环稳定运行。

### 4. 大 API Key (Master Key) 与多策略子 Key 调度
- **多层级主从 Key 架构**：可创建「👑 大 API Key (Master Key)」，在其下挂载多个普通子 Key，对外仅暴露一把统一密钥：
  - **按余额从高到低 (`balance-desc`)**：优先路由至剩余预算最多的子 Key。
  - **自定义先后顺序 (`priority`)**：严格按配置排序依次消耗，耗尽后自动顺延下一个子 Key。
  - **随机均衡分配 (`random`)**：随机分散并发流量至可用子 Key。
- **精细化密钥管理**：
  - 列表直接点击即可查看**完整 API Key 并一键复制**、查看详细用量统计（请求数、Token 消耗、已耗积分）。
  - 支持为每个 Key 指定名称高亮颜色、**新增额度**、**刷新/重置额度**、永久删除密钥。
  - 支持导入第三方生态密钥（如 OpenCode `opencode-free-apikey`）并展示专属紫色标签。

### 5. 全自动每日签到与三阶段核验
- **幂等防重与真实回执**：执行「前置状态检查 -> 签到请求 -> 后置状态确认」，已签到账号真实反馈「已签到」，新签到成功账号精确记录成功时间（精确到秒）与奖励积分数。
- **双时段定时巡检**：开启「自动全账号签到」后，不仅在服务启动时自动巡检一次，还将在每日 **UTC+8 08:00 与 20:00** 定时自动检查并补领。
- **UI 交互优化**：支持全账号一键批量签到、单账号独立签到，支持签到历史记录快速「收起 / 展开」。

---

## 🚀 详细使用教程 (Quick Start & Usage Guide)

### 第一步：启动服务

你可以直接下载编译好的可执行文件，或按照文末「从源码编译」章节自行构建。

```powershell
# Windows 默认启动（读取同目录 config.yaml，默认监听 127.0.0.1:8800）
.\buddypool.exe

# 自定义监听地址、端口或数据目录
.\buddypool.exe -host 0.0.0.0 -port 8800 -data-dir ./data -config ./config.yaml
```

```bash
# Linux / macOS 启动
chmod +x ./buddypool-linux-amd64
./buddypool-linux-amd64 -host 127.0.0.1 -port 8800 -data-dir ./data
```

**常用启动参数说明：**

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `-config` | `config.yaml` | 指定 YAML 配置文件路径（若不存在会自动生成默认配置） |
| `-host` | `127.0.0.1` | 覆盖配置中的 HTTP 监听地址；设为 `0.0.0.0` 可允许局域网/跨主机访问 |
| `-port` | `8800` | 覆盖配置中的服务端口（Web 控制台与 API 网关共用该端口） |
| `-data-dir` | `data` | 覆盖 SQLite 数据库（`buddypool.db`）与单实例锁文件存放目录 |

> [!TIP]
> 你可以复制仓库根目录下的 [config.example.yaml](config.example.yaml) 为 `config.yaml` 并按需修改（例如设置 `admin_password_hash` 开启管理端鉴权）。

---

### 第二步：接入上游 WorkBuddy 账号

1. 在浏览器中打开控制台：**[http://127.0.0.1:8800](http://127.0.0.1:8800)**。
2. 切换至左侧菜单 **「账号管理」**，点击右上角 **「接入新账号」**：
   - **Windows 推荐**：点击 **「从本机 WorkBuddy 客户端自动导入」**，程序会自动解密并同步你本机已登录的国内版/国际版账号。
   - **扫码登录**：选择 **「官方二维码扫码授权」**，使用手机微信或客户端扫码确认即可。
   - **手动/验证码登录**：支持通过手机号验证码或直接粘贴凭据接入。
3. 接入成功后，列表会展示账号备注、版本渠道（国内版橙色扫光 / 国际版紫色扫光）、健康状态与实时剩余积分。点击右侧 **「编辑」** 可随时修改备注或安全删除账号。

---

### 第三步：创建额度池与分发 API Key

1. 切换至 **「额度池与 API 密钥」** 标签页。
2. 新建一个额度池（如「默认高可用池」），勾选需要参与分流的健康账号，选择池调度策略（例如按剩余额度优先或轮询）。
3. 点击 **「在额度池中创建 API Key」**：
   - 输入密钥名称，选择高亮显示颜色，可选填写总积分预算、RPM/TPM 限流或模型白名单。
   - 如需统一调度多把密钥，可勾选 **「设置为大 API Key (Master Key)」**，勾选下属子 Key 并选择分发顺序（`按余额从高到低` / `自定义顺序` / `随机分配`）。
4. 创建后，可在列表任意行点击打开详情弹窗，查看实时消费统计与完整密钥，并点击 **「一键复制」**。需要调整限额时，可随时点击 **「新增额度」** 或 **「刷新额度」**。

---

### 第四步：开启自动签到与实时监控

1. 切换至 **「签到与计划任务」**，开启右上角 **「自动全账号签到」** 开关，或手动点击 **「一键全账号批量签到」**。
2. 每次签到完成后，可切换回 **「系统总览」**，确认 **「当前总额度」**、**「今日消耗 Token」**、**「本周消耗 Token」** 与 **「累计消费积分」** 已同步更新。
3. 在 **「请求账本」** 中可审计每一次调用的模型映射、Token 明细、积分核销与重试详情。

---

### 第五步：第三方客户端接入配置

将下方配置填入你的 AI 客户端中（以默认本机端口 `8800` 为例）：

#### 1. DeepSeek Harness / Claude Code / OpenAI 通用客户端
- **Base URL / API Host**: `http://127.0.0.1:8800/v1`
- **API Key**: 填入你在 BuddyPool 中创建的密钥（例如 `bp-...` 或大 Key）
- **推荐模型**: `deepseek-v4.1-flash`、`deepseek-v4-pro`、`glm-5.3-flash`

#### 2. Cursor
1. 打开 `Cursor Settings -> Models`。
2. 开启 **OpenAI API Key**，填入 BuddyPool API Key。
3. 展开 **Override OpenAI Base URL**，填写：`http://127.0.0.1:8800/v1`。
4. 添加自定义模型名（如 `deepseek-v4.1-flash`、`hy4flash`、`glm-5.3` 等）。

#### 3. Cherry Studio / NextChat / LobeChat
- **接口地址 (API Host)**: `http://127.0.0.1:8800`（若客户端不会自动拼接 `/v1`，请填写 `http://127.0.0.1:8800/v1`）
- **API 密钥**: `bp-...`
- 点击「获取模型列表」即可自动同步可用模型。

#### 4. cURL 快速测试

```bash
# 1. 获取模型列表
curl http://127.0.0.1:8800/v1/models \
  -H "Authorization: Bearer bp-YOUR_API_KEY"

# 2. 发起对话请求（支持 stream: true / false 及 tools 工具调用）
curl http://127.0.0.1:8800/v1/chat/completions \
  -H "Authorization: Bearer bp-YOUR_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "deepseek-v4.1-flash",
    "messages": [
      {"role": "user", "content": "你好！请简要介绍 BuddyPool 的特性。"}
    ],
    "stream": false
  }'
```

#### 5. Python SDK 调用示例

```python
from openai import OpenAI

client = OpenAI(
    api_key="bp-YOUR_API_KEY",
    base_url="http://127.0.0.1:8800/v1",
)

stream = client.chat.completions.create(
    model="deepseek-v4.1-flash",
    messages=[
        {"role": "system", "content": "You are a helpful coding assistant."},
        {"role": "user", "content": "用 Python 实现一个快速排序"},
    ],
    stream=True,
)

for chunk in stream:
    if chunk.choices and chunk.choices[0].delta.content:
        print(chunk.choices[0].delta.content, end="", flush=True)
```

#### 💡 关于将 API Key 分享给他人或跨设备使用
- 默认情况下，网关监听在 `127.0.0.1:8800`，**仅允许你本机程序访问**。
- 如果你想将分配的子 Key 分享给团队成员或在其他电脑上使用，需要在你的运行机器上使用 `-host 0.0.0.0` 启动（并确保防火墙放行 `8800` 端口或通过局域网 IP / 内网穿透 / 反向代理暴露服务），然后将对应的 `http://<你的IP或域名>:8800/v1` 与生成的 API Key 提供给对方。
- **公网/局域网暴露安全提示**：一旦设置 `-host 0.0.0.0`，请务必在 `config.yaml` 中配置 `admin_password_hash`，防止未授权访问后台管理接口。

---

## 📡 API 接口参考清单 (API Reference)

更多接口模型定义可参阅 [docs/openapi.yaml](docs/openapi.yaml) 与 [docs/upstream-capabilities.md](docs/upstream-capabilities.md)。

| 端点路径 | 方法 | 鉴权方式 | 用途说明 |
| :--- | :--- | :--- | :--- |
| `/health` | `GET` | 无需鉴权 | 服务健康检查与版本号探测 |
| `/v1/models` | `GET` | Bearer API Key | 获取当前 Key 允许访问的上游模型列表 |
| `/v1/chat/completions` | `POST` | Bearer API Key | OpenAI 兼容对话接口（支持 SSE 流式、非流式与 `tool_calls`） |
| `/api/self/quota` | `GET` | Bearer API Key | API Key 所有者自助查询剩余额度、限流策略与大 Key 状态 |
| `/api/self/usage` | `GET` | Bearer API Key | API Key 所有者自助查询个人消耗记录与 Token 汇总 |
| `/api/admin/overview` | `GET` | 管理员 / 本机免密 | 获取当前总额度、今日/本周消耗 Token、累计积分等总览指标 |
| `/api/admin/accounts` | `GET / POST` | 管理员 / 本机免密 | 纳管账号列举、凭据导入、刷新与备注更新 |
| `/api/admin/pools` | `GET / POST / PUT / DELETE` | 管理员 / 本机免密 | 额度池管理与账号绑定 |
| `/api/admin/keys` | `GET / POST / PUT / DELETE` | 管理员 / 本机免密 | 发行、配置、充值/刷新额度及永久删除 API Key |
| `/api/admin/checkin/*` | `GET / POST` | 管理员 / 本机免密 | 单账号签到、批量签到、历史记录及定时计划开关 |
| `/api/admin/backup` | `GET` | 管理员 / 本机免密 | 导出加密/脱敏配置备份与系统诊断报告 |

---

## 🔒 安全与隐私保障 (Security & Privacy)

1. **纯本地运行与零遥测**：所有数据（账号密文、额度池配置、请求账本）全部存储在本地 SQLite 数据库（`data/buddypool.db`）中，无任何第三方上传或远程遥测逻辑。
2. **操作系统级密钥保护**：
   - Windows 优先调用系统 **DPAPI** 加密上游 Access Token 与 Refresh Token；Linux / macOS 采用 **AES-256-GCM** 加密存储。
3. **Host 与 Origin 防护**：内置 `SecurityMiddleware`，对本地管理端请求实施 Host 头与 Origin 校验及 CSRF Token 保护，防范 DNS 重绑定攻击。
4. **洁净开源发布**：配置了完善的 [.gitignore](.gitignore)，绝不包含个人数据库（`*.db`）、私密配置（`config.yaml`）及任何个人隐私数据。

---

## 🔨 从源码编译与测试 (Build & Test)

环境要求：**Go 1.27+**（或支持 `GOTOOLCHAIN` 自动下载的 Go 1.22+ 环境）。

```bash
# 1. 克隆仓库并进入目录
git clone https://github.com/your-username/BuddyPool.git
cd BuddyPool

# 2. 运行全部单元测试、集成测试与端到端测试
go test -v ./tests/unit ./tests/integration ./tests/e2e

# 3. 编译当前平台二进制（Windows 示例）
CGO_ENABLED=0 go build -ldflags="-s -w" -o dist/buddypool.exe ./cmd/buddypool

# 4. 交叉编译 Linux amd64 / arm64
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o dist/buddypool-linux-amd64 ./cmd/buddypool
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags="-s -w" -o dist/buddypool-linux-arm64 ./cmd/buddypool

# 5. 交叉编译 macOS Apple Silicon (arm64) / Intel (amd64)
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -ldflags="-s -w" -o dist/buddypool-darwin-arm64 ./cmd/buddypool
CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -ldflags="-s -w" -o dist/buddypool-darwin-amd64 ./cmd/buddypool
```

Windows 下也可直接运行内置构建打包脚本，一次性完成测试、编译、压缩与 SHA-256 校验文件生成：

```powershell
powershell -ExecutionPolicy Bypass -File .\scripts\build.ps1
```

---

## ❓ 常见问题 (FAQ)

- **Q：为什么国际版账号无法参加每日签到？**
  - A：WorkBuddy 国际版（`www.workbuddy.ai`）官方平台本身暂未开放每日签到领积分活动（仅国内版 `www.workbuddy.cn` 支持），系统会自动识别并在界面标注为紫色「国际版无活动」跳过执行。
- **Q：修改 `config.yaml` 后如何生效？**
  - A：保存配置文件后重启 BuddyPool 服务即可生效，所有已绑定的账号和 API Key 保存在数据库中不会丢失。
- **Q：如何升级新版程序而不丢失已有账号？**
  - A：停止旧进程后，直接用新版本 `buddypool.exe` 覆盖旧文件，保留原有的 `data/` 目录与 `config.yaml` 即可无缝平滑升级（数据库结构会在启动时自动迁移）。

---

## 📄 开源许可证 (License)

本项目遵循 [MIT License](LICENSE) 开源。第三方开源组件与协议参考详情见 [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md)。
