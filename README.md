# OpenAI Proxy

一个只负责 API Key 配置和 OpenAI 兼容转发的 Go 服务：

- 支持 `/v1/chat/completions`（文生文，兼容流式 SSE）
- 支持 `/v1/images/generations`（图片生成）
- 支持 `/v1/models`
- 不代理 OpenAI Dashboard/Billing 内部接口（例如 `/v1/dashboard/billing/subscription`）；用量和费用请在管理页面查看
- 日志、Key 状态时间和用量月份统一按北京时间（`Asia/Shanghai`）记录与展示，不修改服务器系统时区
- 支持 `http://`、`https://`、`socks5://`、`socks5h://` 出站代理，并兼容常见拼写 `socket5h://`
- 使用一个固定的客户端访问秘钥，多个上游 OpenAI Key 可按轮询、权重或会话分配
- 每个 Key 复用独立 HTTP Transport/连接池，带连接超时、响应头超时、请求超时、重试退避和 `Retry-After`
- 可选管理页面可新增、编辑、删除、启用/禁用 Key，配置即时生效并持久化（默认关闭）

## 启动

```bash
go mod tidy
go run ./cmd -config config.yaml
```

默认上游为 `https://api.openai.com`。将 `config.example.yaml` 复制为 `config.yaml`，按需修改 `project_key`、`key_strategy`、`server`、`logging` 和 `keys` 配置。`project_key` 是客户端调用本代理服务时唯一使用的固定秘钥，不需要放在 `keys` 中。`logging.path` 填写日志目录，程序会自动生成 `openai-proxy.log`，同时输出到 stderr。

`logging.max_files` 表示日志总文件数，包含当前日志文件；单个日志文件默认超过 100MB 后自动压缩轮转。例如 `max_files: 7` 最多保留当前文件和 6 个历史文件。

运行日志默认打开「请求计费」（近 7 天），可按本地 Key、时间、计价状态和完整请求 ID 查询。「错误记录」显示 SQLite 中最近 200 条错误（跨重启保留，带实际选中的 Key ID、名称和请求模型）。两者独立分页，每页 20 / 50 / 100 条，切换标签保留位置。翻阅历史不会被新请求挤动；点刷新才回首页读取最新数据。用量页的「N 笔未计价」可直达对应 Key 的周期明细。

在管理页「运行日志 → 请求计费」可按请求 ID 对照错误记录，查看已入账请求的 Token、本地估算金额或未计价原因。此处与用量页读取同一份 SQLite 账本，不会重复计费。入账成功后，`openai-proxy.log` 和 stderr 也会输出 `msg="request billing recorded"`：`pricing_status=priced` 时有 `estimated_nano_usd`（十亿分之一美元），否则只记录原因，不把未知金额记为零。历史明细可在页面查看，文件日志不追补；报表汇总以 SQLite 为准。

失败请求的本地估算为 `$0.00`，计入「已计价」。升级后，账本中原标记为「非成功响应」的 HTTP 失败明细会自动改为零元，并同步更正当前周期的已计价笔数；成功但缺少用量或费率的请求仍为「未计价」。遇到 `codex_byok_restricted_by_api_credit_promo` 时，管理页提示「当前密钥暂时无法用于 Codex 客户端。你可以换用支持 Codex Cli 或者CC GUI，或联系管理员获取帮助。」，错误详情保留上游原文。这类 HTTP 400 即使没有错误码，只要匹配到相同的英文限制说明，下游也会收到中文提示和原状态码，不会收到英文说明或账单链接。其他上游 HTTP 错误仍原样转发。

图片生成等长耗时请求默认允许等待 30 分钟，包括服务端写响应、上游整体请求和等待上游首字节的时间。需要更长时间时，可在 `upstream` 中设置 `request_timeout`、`response_header_timeout`，并同步增大 `server.write_timeout`。

## 调用

**排查“模型测试通过，但实际请求失败”：** 默认测试和批量测试只调用 `GET /v1/models/{model}`，不验证生成权限。需要验证生成时，在单个 Key 的测试窗口选择「生成测试（可能计费）」；它仅使用所选 Key 向 `/v1/responses` 发送一次固定短请求（`store:false`，最多 16 个输出 Token），计入本地账本。普通 Responses 测试也不等于 Codex 专用客户端权限。旧版的错误正文不补录；已有请求可在「运行日志 → 请求计费」按完整请求 ID 和「全部时间」查询归属。容器升级时请持久挂载 `config.yaml.usage.db` 所在目录。

### Chat 客户端使用 Responses 上游

默认情况下，客户端仍然 `POST /v1/chat/completions`，读取 `choices[0].message` 或流式 `choices[0].delta`；代理只向上游 `POST /v1/responses`，不会在出错后改走另一种协议再次生成。直接调用 `/v1/responses` 不做转换。若上游仅支持原生 Chat 或依赖下面未实现的 Chat 特性，可设置 `upstream.chat_protocol: chat` 并重启，恢复原样转发。

| Chat 参数 | 向上游发送 |
| --- | --- |
| `max_tokens` **或** `max_completion_tokens` | `max_output_tokens`，指定至少 16 的整数；同时传两个会返回 400 |
| `messages` | `input`，保留 system / developer / user / assistant 的顺序；支持文本及用户 `image_url` 图片输入 |
| 函数 `tools`、指定函数的 `tool_choice` | 转换为 Responses 的扁平函数格式；历史 `tool_calls` 和 `role: tool` 通过 `call_id` 匹配 |
| `response_format`、`verbosity`、`reasoning_effort` | 分别转换为 `text.format`、`text.verbosity`、`reasoning.effort` |
| `stream_options.include_usage` | 不转发该 Chat 字段。仅显式为 `true` 时向客户端返回额外的空 `choices` 用量分片；本地始终从原始上游响应记账 |

未显式设置 `store` 时代理发送 `false`。`temperature`、`top_p` 等同名参数原样传递，仍须模型本身支持。多候选 `n>1`、非空停止序列、音频、旧版 `functions/function_call` 等未实现的选项会明确返回 400，不静默丢弃。上游正常结束时 SSE 返回 `[DONE]`；中途出错不会伪造成功的结束标记。兼容转换的单个 JSON 响应或单个 SSE 事件上限为 32 MiB。

用量页的请求和 Token 数以 `k`（千）、`M`（百万）、`亿`、`万亿` 缩写，悬停可查看原值。费用分为两种口径：

- **本地 Token 估算**：无需官方 Key ID，也不用同步账单。每个收到上游响应的请求按本地 Key 记入 SQLite 的 `request_ledger`，与周期汇总在同一笔事务内提交。记录请求编号、完成时间、请求模型与返回模型、HTTP 状态、Token 明细、当次费率与金额，不保存提示词、回复或秘钥。历史明细统一在「运行日志 → 请求计费」中分页查看，清零只清除当前周期汇总。
- **可选的后台对账**：配置 `OPENAI_ADMIN_API_KEY` 后，可通过管理前缀下的 `POST /api/usage/sync` 同步组织账单。用量页不展示或自动同步官网账单；`openai_key_id` 仅用于费用匹配，不影响本地计价。

用量页顶部显示当前周期的**本地估算费用**和已计价笔数，展开「查看固定模型单价」可查看实际生效的费率。默认费率随程序内置（源文件 `internal/server/model_prices.json`，参考 [OpenAI API Pricing](https://developers.openai.com/api/docs/pricing) 与对应模型文档）。不联网拉取价格，也不需要管理员 Key。

**手动改价或添加模型：**在运行时使用的 `config.yaml` 同目录创建 `model_prices.json`，只写要覆盖的完整模型行；其他模型继续使用内置价格。以下例子的单位均为 **USD / 百万 Token**：

```json
{"gpt-4o-mini": {"input": 0.15, "cached": 0.075, "output": 0.60}}
```

改完重启即可，无需重新编译。`input` 和 `output` 必填，价格最多三位小数。可选 `image_input`、`cached_image` 区分图像输入，`write_30m`、`write_12h` 区分不同缓存写入时长，`long_context_272k: true` 表示输入超过 272,000 时整笔输入和缓存费率翻倍、输出费率为 1.5 倍。覆盖既有模型时请保留适用的字段。缺少实际用到的费率或拆分时，显示「未计价」，不按零元处理。格式错误会阻止启动，避免静默使用错误单价。

按上游返回模型计价；未返回时使用请求模型。先匹配完整名称，再按去掉日期后缀的模型查价。标准档以外的请求、未知模型不套用其他价格。费率与金额以十亿分之一美元为整数单位随请求冻结；手动更新只影响之后的请求，不重算历史。工具调用、税费、折扣及区域附加费等不在 Token 估算内。

用量保存在配置文件旁的 SQLite 数据库（默认 `config.yaml.usage.db`）。第一次启动新版服务会自动导入同路径的 `.usage.json` 旧统计，保留原文件。配置文件所在目录须可写；容器部署时应持久挂载整个目录。

收到上游响应的请求在转发结束时按 Key 记一次，请求数与上游报告的 Token 在同一事务中累加；不保存提示词、回复或图片。仅在原生 `chat` 直通模式下，流式聊天沿用旧行为：默认补充 `stream_options.include_usage: true`，显式 `false` 则保留。如果上游没有返回 `usage`（如模型列表、错误响应或流在用量事件前中断），只记请求，不估算 Token。旧记录中未采集的 Token 无法从请求次数还原。

```bash
curl http://127.0.0.1:8080/v1/chat/completions \\
  -H 'Authorization: Bearer client-demo' \\
  -H 'Content-Type: application/json' \\
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"你好"}]}'
```

图片接口：

```bash
curl http://127.0.0.1:8080/v1/images/generations \\
  -H 'Authorization: Bearer client-demo' \\
  -H 'Content-Type: application/json' \\
  -d '{"model":"gpt-image-1","prompt":"一只戴墨镜的猫"}'
```

如果未配置 `base_url`，默认使用 `https://api.openai.com`。客户端始终使用顶层 `project_key` 访问代理；`keys[].upstream_key` 是转发给 OpenAI 的 Key，客户端不需要也不能选择上游 Key。`key_strategy: round_robin` 表示平均轮询，`key_strategy: weighted` 表示按每条线路的 `weight` 比例分配。

### 粘性路由（多 Key 对话）

在「秘钥池 → 分配方式」选择「粘性路由（按会话）」并保存，或在 YAML 顶层设置 `key_strategy: sticky`。默认仍为轮询。粘性路由支持 `POST /v1/chat/completions` 和 `POST /v1/responses`（含流式），先筛选支持模型的可用 Key，再按模型和会话选 Key：

- 可以为每个会话生成一个不含个人信息的标识，例如发送请求头 `X-Proxy-Session-ID: thread-42`；同一会话各轮复用该值。此头只在代理内使用，不转发上游。
- 没有该头时，读取 JSON 请求体中的 `"prompt_cache_key": "thread-42"`，这个字段照常转发上游。两者都为空、或访问其他接口时使用轮询。不要让所有用户共用一个标识，否则同一模型的流量会集中到一把 Key。
- 使用稳定 Key ID 计算路由，不存储会话或提示词。候选 Key 和 ID 不变时，重启或调整列表顺序不改变选择；停用首选 Key 后会改用剩余候选。明确的额度耗尽仍按现有机制切换；粘性模式不额外重试网络错误，也不使用 `weight`。
- 验证时启用至少两把支持同一模型的 Key，用同一标识连续请求，再按请求 ID 在「运行日志 → 请求计费」核对上游 Key 编号。Key 一致表示路由生效，`cached_tokens` 大于零才表示上游缓存实际命中。

## 代理策略

- `fixed`：默认策略。使用 `proxy`，或者 `proxies` 中的第一个代理。
- `round_robin`：每次请求按顺序轮换 `proxies` 中的代理。
- `failover`：按顺序尝试代理；网络错误以及配置的临时 HTTP 状态码会切换到下一个代理。
- `proxy` 是单代理兼容写法；配置多个代理时使用 `proxies`，二者不能同时配置。
- `proxy` 和 `proxies` 都未配置时默认直连，不设置任何出站代理。
- 管理页重新编辑 Key 时，勾选「修改代理配置」可查看已保存的模式和地址。带凭据或其他私密 URL 内容的地址仅显示主机，保留该行即可沿用完整配置；替换时请输入完整地址。要恢复直连，请清空固定代理和代理池后保存。
- 为避免普通 POST 被重复提交，`failover` 只会对 GET/HEAD/OPTIONS、配置了 `Idempotency-Key` 的请求，或显式允许非幂等重试的请求切换代理；流式请求不跨代理重试。
- 所有 `keys` 条目共用顶层 `project_key`；不要为不同上游 Key 配置不同客户端 Key。

示例：

```yaml
keys:
  - upstream_key: sk-your-openai-key
    strategy: round_robin
    proxies:
      - http://127.0.0.1:7890
      - socks5h://127.0.0.1:1080

  - upstream_key: sk-your-openai-key
    # 未设置 proxy/proxies，默认直连
```

## 稳定网络策略

- 对连接失败、超时和配置的临时 HTTP 状态码重试；请求体会在内存中缓存以支持重试。
- 默认不重试非幂等请求，避免普通 POST 在上游已处理但响应丢失时重复扣费。
- 普通 POST 默认不重试；如果连接在请求头写出前失败，会安全重试有限次数；请求带有 `Idempotency-Key` 时还允许按状态码有限重试，流式请求不会自动重试。
- 429/503 等响应优先读取 `Retry-After`，否则使用指数退避并加入抖动。
- SSE 流式响应按块转发，不缓冲完整响应。

## Key 池和管理页面

项目只使用一个固定的 `project_key` 作为客户端访问秘钥。请求会在多个启用的上游 Key 之间按 `key_strategy` 采用轮询、权重或粘性分配；当上游明确返回额度耗尽（例如 `insufficient_quota`、`billing_hard_limit` 或额度耗尽提示）时，该 Key 会自动禁用，并继续尝试下一个 Key。管理页面支持新增、编辑、删除、启用/禁用上游 Key，并可配置权重、代理和策略；操作会立即重建运行时路由，并原子写回启动时使用的 YAML 配置文件：

```yaml
admin:
  enabled: true
  path: "/admin"
  api_key: "replace-with-a-long-random-admin-key"
  test_model: "gpt-4o-mini"

keys:
  - upstream_key: sk-first-key
  - upstream_key: sk-second-key
```

打开 `http://127.0.0.1:8080/admin` 后，先使用 `admin.api_key` 登录，页面会通过 HttpOnly 会话 Cookie 访问管理接口。页面只展示脱敏后的 Key 状态和最近 200 条错误；编辑已保存的 Key 时，可以点击“一键获取模型”，从该 Key 对应的上游 `GET /v1/models` 拉取模型列表，再通过搜索、多选、全选或清空选择配置模型能力，也可以补充 `gpt-4o-*` 等自定义规则。新增 Key 需要先保存，之后再获取模型。每个 Key 仍可输入模型名称（例如 `gpt-4o-mini`）调用 `GET /v1/models/{model}` 测试，该测试不会创建聊天请求。管理接口仍兼容 `X-Admin-Key` 或 `Authorization: Bearer ...`，管理页面默认关闭，建议仅在内网或 HTTPS 后使用。配置文件中的每条 Key 会自动获得稳定 `id`，不要手工复用已有 ID。

管理页面的“用量统计”是独立页面，提供本地代理统计、每个 Key 的 Token 明细、按 Key 手动/批量清零。每个 Key 可在秘钥编辑页配置 `usage_reset_day`（1-28），系统在北京时间每月对应日期 00:00 自动开始新周期；不配置时默认为每月 1 日。每个 Key 还可以配置 `models` 模型能力列表，例如 `models: [gpt-image-1]` 只接收图片模型请求，`models: [gpt-4o, gpt-4o-mini]` 只接收指定文本模型；以 `*` 结尾支持前缀匹配，留空表示通用 Key。请求会先按模型能力筛选 Key，再在匹配集合内按配置的 `round_robin`、`weighted` 或 `sticky` 策略分配；如果没有匹配的专用 Key，则回退到通用 Key。组织管理员 API Key 可写在配置文件顶层的 `OPENAI_ADMIN_API_KEY` 字段，也可用同名环境变量覆盖（非空时优先）。修改配置后需重启；配置文件含明文密钥，请限制文件权限并勿提交到版本库；后台对账接口读取当前自然月组织级 Costs 数据。每个上游 Key 的“OpenAI 官方 Key ID”不是 `sk-...` 秘钥字符串，而是官方账单返回的 `api_key_id`，用于费用匹配。官网费用按 OpenAI 自然月口径汇总，本地清零不会删除官网账单。可选地使用 `OPENAI_COSTS_API_URL` 指向兼容的 Costs API 地址。同步失败不会覆盖上一次成功的官网费用，也不会影响本地 Token 统计。
