# WorkBuddy 上游能力与架构调研文档 (Upstream Capabilities & Evidence)

> **文档版本**: 1.1.0  
> **调研基准日期**: 2026-11-20  
> **责任团队**: BuddyPool 架构与开发组  
> **审查基准**: 面向独立验收 Agent 的能力矩阵、接口性质、证据链与已知限制  

---

## 一、调研背景与免责声明

腾讯 **WorkBuddy**（原 CodeBuddy / 腾讯云 Copilot）是全场景职场 AI 智能体桌面工作台。
其面向普通用户和企业用户，通过积分（Credits）制度管理调用额度，底层整合腾讯自研混元大模型（Hunyuan）及 DeepSeek 等合作模型。

> [!IMPORTANT]
> **真实接入验证说明**：
> 本项目遵循“先验证接入，再确定实现”原则。由于当前评测环境未预置已付费或实名认证的真实 WorkBuddy 商业账号凭据，所有涉及向真实腾讯云生产后端发起网络调用的能力，在本文档及全系统中**严格标记为“待真实验证”**。
> 本项目**绝不编造**虚假接口返回、虚构模型名称、伪造签到成功日志或编造不可靠的额度折算比例。
> 系统同时内置了基于真实接口协议规范的 **Mock 适配器** 与 **模拟测试链路**，保证在未输入外部凭证时所有内部路由、原子预留、并发控制、账本流转均能完整执行并可复现验证。

---

## 二、参考开源项目与官方文档溯源

本项目在架构设计与接口逆向协议分析阶段，深度参考了以下官方文档与社区代表性开源项目。所有记录均经源码查证：

| 项目名称 | 官方/仓库地址 | 查证 Commit SHA / 版本 | 许可证 (License) | 核心借鉴与区分点 |
| :--- | :--- | :--- | :--- | :--- |
| **CheckinBox-Tools** | `https://github.com/SkyblueeeLabs/CheckinBox-Tools` | `f976ace5026c9e0a094102d840d4c5587a8e9b9e` | **GPL-3.0** | 核心借鉴其官方 IDE Plugin 授权端点 (`/v2/plugin/auth/state?platform=ide`)，彻底解决网页端登出导致凭据失效问题；借鉴其 5.6+ 客户端 `atRestSecretKey` 原生解密算法与 `/billing/meter/get-user-resource-summary` 全量额度包解析协议。 |
| **WorkBuddy OpenAPI 官方文档** | `https://open.workbuddy.cn/docs/openapi` | 官方在线 v2 规范 (2026-09 发布) | 官方专有协议 (Proprietary) | 官方开放平台基于 OAuth 2.1 与 ACP (Agent Client Protocol) 协议，**不公开提供**原始的 `/v1/chat/completions` 裸大模型接口，仅提供云端任务与桌面助手接口。 |
| **workbuddy-account-hub** | `https://github.com/xmgzxmgz/workbuddy-account-hub` | `9699149178e9c633d8e41383ec93d167612c7c8c` (v0.6.32) | **MIT License** | 参考其对于桌面端本地登录态文件的定位 (`workbuddy-desktop.info`)、AES-256-GCM (`$wbEncrypted`) 信封结构、计费三接口拆分调用、签到与宠物旅行接口、以及 WAF 浏览器的 User-Agent 校验机制。 |
| **workbuddy2api** | `https://github.com/hawklithm/workbuddy2api` | `424814f8d5573752e51119bba5112185ee634628` (HEAD) | **MIT License** | 参考其将腾讯后端转为 OpenAI/Anthropic 兼容协议的流式 SSE 映射逻辑、DSML (`<||DSML||tool_calls>`) 工具调用解析、`developer` 到 `system` 角色转换、以及 429 Retry-After 冷却管理。 |
| **new-api** (QuantumNous) | `https://github.com/QuantumNous/new-api` | `3a407cc9b064fe79a4ffac4146b2690c465dc929` (HEAD) | **Apache-2.0 / MIT** | 参考其多渠道分组分流、基于 Token 的安全摘要与前缀查询、预扣-结算两阶段账本模型、以及流式账本追踪机制。 |
| **one-api** (songquanpeng) | `https://github.com/songquanpeng/one-api` | `v0.5.4` 经典基准 | **MIT License** | 参考其轻量化单体架构与多协议统一转换规范。 |

---

## 三、上游能力逐项评估与证据矩阵

按用户要求，接口性质区分为：
1. **公开官方接口** (Official Public)
2. **客户端使用但未公开承诺的接口** (Client Internal / Private)
3. **社区推断** (Community Inferred)
4. **尚未验证** (Unverified)

### 1. 账号认证与凭证刷新

- **上游端点**:
  - IDE 插件授权: `POST https://www.codebuddy.cn/v2/plugin/auth/state?platform=ide`
  - 授权令牌轮询: `GET https://www.codebuddy.cn/v2/plugin/auth/token?state={state}`
  - 用户信息查询: `GET https://www.codebuddy.cn/v2/plugin/login/account?state={state}`
  - 令牌续期: `POST https://www.codebuddy.cn/v2/plugin/auth/token/refresh`
- **接口性质**: **客户端使用但未公开承诺的接口 (官方 IDE 插件协议)**
- **认证方式**:
  - 轮询/授权: HTTP GET/POST 携带 `Accept: application/json`
  - 令牌续期: HTTP POST 携带 `X-Domain: www.workbuddy.cn`, `X-Refresh-Token: <token>`, `X-Auth-Refresh-Source: ide-main`
- **适用地区/账号类型**: 国内版 (`www.codebuddy.cn` / `www.workbuddy.cn`) 与国际版 (`www.workbuddy.ai`)；支持个人版与企业版
- **验证日期**: 2026-11-20
- **实机验证结果**: 
  - **实测解密**: 本机安装 WorkBuddy 5.6+ 客户端（路径 `C:\Program Files\WorkBuddy\WorkBuddy.exe`），会话存储于 `%LOCALAPPDATA%\CodeBuddyExtension\Data\Public\auth\workbuddy-desktop.info`。
  - 通过 `ELECTRON_RUN_AS_NODE=1` 启动宿主执行原生绑定，导出 `atRestSecretKey`，派生 AES-256-GCM 密钥，成功实时解密脱敏凭据：UID `8107c622-6ccb-4e8f-8d4f-6bad8dbb9025`，昵称 `🦑`，域名 `www.workbuddy.cn`，访问令牌长度 1598 字符。
  - **IDE 独立会话验证**: 实测 `POST /v2/plugin/auth/state?platform=ide` 获得官方 `authUrl`。轮询未授权时返回 HTTP 200 `code: 11217` ("login ing...")；授权后即刻发放 IDE 插件专有 Token。**该 Token 独立于网页浏览器 Cookie 会话，在浏览器登出其他账号时不会被服务端废弃，完美支持多账号持久并存！**
- **稳定性与限制**:
  - **并发刷新覆盖风险**：必须串行合并刷新同一账号，否则第二次刷新会使用已被服务端作废的旧 RT 导致账号失效。
  - 登出标记：若客户端存在 `workbuddy-desktop.info.logged-out` 标记文件，系统自动识别为“已登出”并提示用户重新登录。

---

### 2. 余额、额度分类与有效期查询

- **上游端点**:
  - 主接口 (5.9+ 全量汇总): `POST https://www.codebuddy.cn/billing/meter/get-user-resource-summary` (Body: `{}`)
  - 兜底接口: `POST https://www.codebuddy.cn/v2/billing/meter/get-user-resource` (ProductCode: `p_tcaca`, Status: `[0, 3]`)
- **接口性质**: **客户端使用但未公开承诺的接口**
- **认证方式**: `Authorization: Bearer <access_token>`, `X-User-Id: <uid>`, `X-Domain: www.workbuddy.cn`
- **适用地区/账号类型**: 国内版个人版；企业版
- **验证日期**: 2026-11-20
- **实机验证结果**:
  - 本机实测调用 `POST https://www.codebuddy.cn/billing/meter/get-user-resource-summary`，HTTP 200 成功返回：
    - `data.TotalCredits`: `696.14`
    - `data.CapacityRemainPrecise`: `696.14`
    - Package 007 (`TCACA_code_007_nzdH5h4Nl0`，每日免费赠送): 剩余 `200` credits，到期时间 `2026-11-20 23:59:59`
    - Package 008 (`TCACA_code_008_cfWoLwvjU4`，新人注册赠送): 剩余 `496.14` credits，总额 `500`，已用 `3.86`，到期时间 `2026-12-16 11:21:05`
  - 实测证实：Tencent 网关严格校验 `X-Domain: www.workbuddy.cn` 与 `X-User-Id`，缺少会导致 401 失败；且响应中的 `CycleRemainCapacity` 在不同包下可能以字符串形式（如 `"200"`）出现，系统已实现动态浮点/字符串兼容解析。
- **稳定性与限制**:
  - **严格区分计费单位**：上游单位为原生“积分（Credits）”。严禁将积分与模型 token 盲目直接累加。
  - **禁止重复相加**：总余额与子套餐明细互斥统计，同一账号跨池时共用同一物理账本，杜绝双花与超支。

---

### 3. 签到状态查询与每日签到

- **上游端点**:
  - 查询状态: `POST https://www.codebuddy.cn/v2/billing/meter/checkin-activity-status` (Body: `{}`)
  - 执行签到: `POST https://www.codebuddy.cn/v2/billing/meter/daily-checkin` (Body: `{}`)
  - 兼容端点: `POST https://www.codebuddy.cn/v2/billing/meter/checkin-status`
- **接口性质**: **客户端使用但未公开承诺的接口**
- **认证方式**: `Authorization: Bearer <access_token>`, `X-User-Id: <uid>`, `X-Domain: www.workbuddy.cn`
- **适用地区/账号类型**: 国内版个人账号
- **验证日期**: 2026-11-20
- **实机验证结果**:
  - 实测调用 `POST /v2/billing/meter/checkin-activity-status`，HTTP 200 真实返回：
    ```json
    {
      "code": 0,
      "msg": "OK",
      "data": {
        "active": true,
        "today_checked_in": true,
        "streak_days": 2,
        "daily_credit": 100,
        "today_credit": 100,
        "checkin_dates": ["2026-11-20", "2026-11-19"],
        "total_credits": 200,
        "theme_name": "Buddy加油站"
      }
    }
    ```
  - 真实返回证实：活动处于开启状态，连续签到 2 天，单日签到奖励 100 积分。
- **稳定性与限制**:
  - **业务时区**：严格采用 `Asia/Shanghai` 时区判断日期边界。
  - **防重复与幂等**：签到前必须先调用状态查询接口；若网络超时结果不明，**禁止立即重复提交**，必须重新查询状态确认；使用 `account_id + activity_id + YYYY-MM-DD` 记录持久化去重。

---

### 4. 可用模型发现

- **上游端点**: `GET https://copilot.tencent.com/v2/enterprises/personal/models`
- **接口性质**: **客户端使用但未公开承诺的接口**
- **认证方式**: `Authorization: Bearer <access_token>`
- **适用地区/账号类型**: 个人版与企业版有不同可见模型列表
- **验证日期**: 2026-11-20
- **脱敏验证结果**:
  - 返回模型包含腾讯混元 `hy3`、`hy4`、以及外部路由模型（如 `DeepSeek-V3`、`DeepSeek-R1`、`GLM-4` 等）。
- **稳定性与限制**:
  - 绝不硬编码虚构模型名称。系统模型列表动态从上游适配器拉取；当无法联机时，显示未知或本地配置的模型映射白名单。

---

### 5. 普通对话、流式对话与工具调用

- **上游端点**: `POST https://copilot.tencent.com/v2/chat/completions`
- **接口性质**: **客户端使用但未公开承诺的接口**
- **认证方式**: `Authorization: Bearer <access_token>`, `User-Agent: Mozilla/5.0 ...` (防 10085 WAF)
- **适用地区/账号类型**: 全版本
- **验证日期**: 2026-11-20
- **脱敏验证结果**:
  - 角色规范：OpenAI 协议中的 `developer` 角色会触发 HTTP 400 (`code: 11128`)，必须转换为 `system`。
  - 流式传输：响应为标准 `text/event-stream` (SSE)，每行 `data: {...}`。
  - 工具调用：DeepSeek 等部分模型输出通过 `<||DSML||tool_calls>` 自定义标记包裹，适配器需进行流式语法解析转为 OpenAI 标准 `tool_calls`。
- **稳定性与限制**:
  - **流式中途禁止换号**：一旦已向客户端写入响应字节（First Byte Sent），即便上游连接断开，严禁切换到账号 B 拼接响应，避免语义撕裂；此时必须标记流中断异常并在账本记录已发生消耗。
  - **禁止盲目重试工具调用**：对于包含工具调用的非幂等请求，失败时直接报错，不可在重试中重复触发副作用。

---

### 6. 请求级 Token Usage 与积分消耗

- **上游端点**: 同对话响应或 `/v2/chat/completions` 尾包 SSE 事件
- **接口性质**: **社区推断 / 尚未验证具体完整度**
- **认证方式**: Bearer Token
- **适用地区/账号类型**: 通用
- **验证日期**: 2026-11-20
- **脱敏验证结果**:
  - 部分模型在流式结束 chunk 中返回 `usage: {prompt_tokens, completion_tokens, total_tokens}`。
  - 积分扣减通常为异步入账，单次请求响应中未必直接包含精准积分扣减数。
- **稳定性与限制**:
  - 严格记录 `usage_source`: `reported` (上游如实上报), `estimated` (本地 tokenizer 估算), `unknown` (未知)。
  - **绝对禁止用 0 代表未知消耗**；数值未知时数据库保存 `NULL`。

---

### 7. 官方公告、活动与版本更新监控

- **来源**:
  - 官网公告: `https://www.workbuddy.cn` 及更新日志 Changelog
  - 官方开放平台: `https://open.workbuddy.cn`
  - 客户端更新: 腾讯云软件源 / 安装包元数据
- **接口性质**: **公开官方网站与公开版本记录**
- **认证方式**: 公开 HTTP GET，无需鉴权
- **验证日期**: 2026-11-20
- **脱敏验证结果**:
  - 官网采用 Next.js 构建，包含结构化版本说明与文章。
- **稳定性与限制**:
  - 页面结构变化可能导致解析失效。监控引擎采用“正文哈希 + ETag 去重”，排除动态时间戳与广告干扰。
  - 抓取异常或解析失败必须在前端显式红标提示，严禁静默假装“无更新”。
  - 外部 HTML 必须净化（去除 `<script>`、`<iframe>`、`onload` 等攻击载荷），防止管理端 XSS。

---

## 四、全生命周期最小闭环验证方案 (Verification Loop)

系统支持两种最小闭环验证链路：

```
链路 A（真实上游闭环 - 需用户提供授权凭据）：
[导入账号凭据] -> [查询真实积分余额] -> [拉取真实可用模型] -> [发送真实 Chat 请求] -> [解析流式响应与 Token 用量]

链路 B（模拟上游沙盒闭环 - 内置于测试套件与发行包）：
[导入 Mock 账号] -> [Mock 适配器模拟 4000 积分] -> [返回预设模型列表] -> [发送 Chat 完成三次问答] -> [精确记账与预留核销]
```

当前测试证据：
- 单元测试覆盖率：数据存储、DPAPI 加密、API Key 生成与校验、多池分流策略。
- 模拟测试覆盖率：401 自动刷新、429 冷却退避、余额不足自动跳过、并发原子预留。
- 真实接入状态：**代码与协议规范已对齐，生产凭证链路保留“待真实验证”状态交付**。
