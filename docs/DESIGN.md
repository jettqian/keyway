# Keyway 技术方案（DESIGN）

- 版本：v1.99。**前端第二批 Strong 架构深化（D1+D2+D4+D7，纯重构，全仓 17 个
  Strong 候选 100% 收官）**：
  ① **统计视图深模块与时间范围归位（D1+D2）**：新增共享统计视图
  `web/src/components/StatsView.tsx`（`useStatsQuery` 统一区间持久化/序列化/
  双接口并发/loading/错误上报，`StatsRangePicker` / `StatsSummaryCard` /
  `StatsGroupTable` / `StatsLinksCard` 按 `mode: 'user' | 'admin'` 选择文案与
  差异行为），用户统计页 `Stats.tsx` 与管理端 `Admin.tsx` StatsTab 均退化为
  薄调用方（Admin.tsx 1116→1048 行），彻底删除 Admin→Stats 的页面间 import；
  `web/src/statsRange.ts` 归口全部日期区间逻辑（新增 `rangeQuery` 序列化、
  `parseSavedRange` 反解、`rangePresetDefs`/`buildRangePresets` 快捷预设），
  消除 4 处散落的 `format('YYYY-MM-DD')`；两端字段顺序、格式化、筛选与交互
  行为完全不变。
  ② **渠道字段↔表单↔入参纯映射模块（D4）**：新增零 React/antd 依赖的
  `web/src/channelForm.ts`（`emptyChannelForm` / `channelToForm` /
  `templateToChannelForm` / `formToChannelInput` / `channelToInput`，及管理端
  模板侧 `emptyTemplateForm` / `templateToForm` / `formToTemplateInput`），
  收拢 `Channels.tsx` 的 emptyInput/applyTemplate/openEdit/submit/
  channelToInput 五处及 `Admin.tsx` TemplatesTab 映射，新建/编辑/套用模板/
  复制/启停切换全部经单一模块流转，杜绝 proxyPolicy、pricingMode、cnyRatio、
  priceMultiplier、modelMapping 等字段静默丢失。
  ③ **组件纯业务规则抽离（D7）**：`LinksTable` 的质量分级/分组排序/延迟基准/
  着色规则抽为 `web/src/linksRules.ts`（`gradeLink`/`buildLinkRows`/
  `latencyColor`/`errorRateTagColor`/`MIN_SAMPLES`）；`Money` 的 USD/CNY
  折算与分层格式化抽为 `web/src/moneyFormat.ts`（`resolveCostParts`）；
  `BackupModal` 的导入结果行映射抽为 `web/src/backupSummary.ts`
  （`buildImportSummaryRows`）；三组件只保留渲染与文案翻译，UI 效果与 i18n
  文案不变。
  新增 `web/tests/` 下 5 个 `node:test` 单测（statsRange / channelForm /
  linksRules / moneyFormat / backupSummary），覆盖序列化反解与回退边界、
  channel↔form↔input 往返无丢字段、模板装载、健康分级与排序基准阈值、
  币种折算与精度、导入结果条目映射。`npm test` 38/38 与
  `tsc -b && vite build` 全绿。
  前版 v1.98。**前端第一批 Strong 架构深化（D5+D3+D9+D8 尾项，纯重构）**：
  ① **错误提示出口收敛（D5）**：新增无 DOM/antd 依赖纯模块
  `web/src/errorMessage.ts`（`extractErrorMessage`：统一收敛 `Error`/`ApiError` →
  非空字符串 → 带 `message` 字符串字段的对象 → `fallback` 兜底，纯空白视为无效）与
  UI 出口 `web/src/reportError.ts`（`reportError`，空文案跳过避免空白 toast）；
  全站 12 个页面/弹窗散落的 50 处 `message.error((e as Error).message)` 样板全部
  收敛为 `reportError`；`BackupModal.tsx` 导出错误解析对齐 `api/client.ts` 口径并
  统一抛 `ApiError` 经 `reportError` 呈现。
  ② **待添目录模型纯模块（D3）**：抽出 `web/src/pendingCatalog.ts`
  （`pendingCatalogModels`），统一处理非数组容错、`trim()`、空串过滤、同名去重与
  稳定字典序排序，供 `NotificationCenter.tsx`（铃铛红点）与 `Models.tsx`（页面横幅）
  共同消费，消除两处派生分叉。
  ③ **死上下文清理（D9）与货币文案归位（D8 尾项）**：确认全仓零 `useOutletContext`
  消费者后移除 `Layout.tsx` 死 `<Outlet context={{ user, setUser }} />`；
  将 `currency.tsx` 中 `CurrencyToggle` 借用的 `stats.currency*` 3 条 i18n key 归位至
  `common.currency*`（同步更新 `zh`/`en` 词典）。
  新增 `web/tests/errorMessage.test.mjs` 与 `web/tests/pendingCatalog.test.mjs`
  `node:test` 单测覆盖核心与边界场景。
  前版 v1.97。**租户隔离规则收敛为 store.Tenant 深接口（C1，纯重构）**：
  `server/internal/api` 下散落的 31 处手写 `user_id = ?` 租户过滤
  （resources / backup / breakers / logs / model_bindings）与 4 处各自实现的
  批量归属校验（`ownsKeys`/`keyKinds`/令牌渠道限定两处 count）收敛为唯一
  深模块 `internal/store/tenant.go`：`st.ForUser(userID)` / 事务内
  `store.ForUserTx(tx, userID)` 构建租户入口，按业务契约收拢密钥域
  （`ListKeys`/`GetKey`/`OwnKeyKinds`（归属校验 + id→kind 一次完成）/
  `CreateKey`（强制覆写归属）/`UpdateKey`/`DeleteKey`）、渠道域
  （`ListChannels`/`ListEnabledChannels`/`GetChannel`/`GetChannelByName`/
  `OwnChannelIDs`/`ClearDefaultChannels`/`UpdateChannel`/`DeleteChannel`（级联
  清理令牌引用））、令牌域（`ListTokens`/`ListActiveTokens`/`GetToken`/
  `CreateToken`/`UpdateToken`/`DeleteToken`）、绑定与熔断可见性域
  （`SetModelBinding` 原子重写 + `ListBreakerStates` 子查询限定本人渠道）；
  `user_id` 过滤只出现在 store 包内。错误契约统一：单个资源跨租户访问与
  不存在一律 `store.ErrNotFound`（不泄露他租户资源存在性），批量归属失败
  `store.ErrNotOwned`。api 层用户私有资源读写全部改走租户入口；导入流程
  在事务内经 `ForUserTx` 同样强制隔离（同名渠道判定改走 `GetChannelByName`）；
  `usage_logs` 聚合统计仍由 usage 深模块统一隔离，全局表/管理端视角与既有
  内部包保留 `st.DB()`。编辑渠道持久化由「列 map Updates / 全量 Save 双分支」
  统一为按列更新（代理留空不变更语义不变）。新增 `store/tenant_test.go`
  表驱动单测（跨租户读写删、批量归属混入他租户/重复 id、事务内隔离、归属
  强制覆写、默认标记清理边界、模型绑定重写与回滚）与 `api` 源码守卫测试
  （api/*.go 非测试文件不得再出现手写 `user_id = ?`/`user_id IN ?`）。
  前版 v1.96。**渠道写校验/应用序列单点化（C3，纯重构）**：渠道创建
  （`handleCreateChannel`）、编辑（`handleUpdateChannel`）与配置导入
  （`importUserConfig` 渠道段）三个写入口各自拼装的校验与字段应用序列
  （基础字段校验 → 个人代理校验 → 仅代理策略校验 → 密钥归属 → 密钥绑定 →
  字段规范化与加密应用）收敛为统一深模块 `api/channel_write.go`
  （`validateAndApplyChannelWrite` + `channelWriteMode`/`channelWriteOptions`），
  三入口走完全相同的 6 步序列。修复既有分叉：`hasPersonalProxy` 参数由调用方
  手拼（创建/导入看新地址、编辑另计已有代理）改为模块内按模式单点判定
  （编辑留空地址 = 不变更，沿用现有个人代理）；导入入口密钥归属按名称重映射
  天然成立（跳过查库）、类型注入事务内映射（新建密钥未提交不可查库）的差异
  在 `channelWriteMode` 集中声明。创建/编辑/导入三处 handler/import 退化为
  精简调用（仅保留 HTTP 语义：模板 404、持久化与熔断清理、导入幂等复用）；
  `validateChannel`/`applyChannelInput`/`validatePersonalProxy`/`validateProxyOnly`
  随序列迁入 `channel_write.go` 内聚。既有三入口对外语义零变化（校验错误文案、
  顺序与落库行为不变）；新增 `api/channel_write_test.go` 表驱动单测直接覆盖
  三模式校验序列、仅代理策略边界、个人代理地址、密钥归属与 OAuth/API 密钥
  绑定校验、以及字段规范化与加密应用。
  前版 v1.95。**模型价目 lookup 链单点化（C8，纯重构）**：计费（`usage.ComputeCost`）、
  公开汇总（`summary.readPrices`）与目录展示（`api/model_catalog`）三处各自手写的
  「模型名 → 价目」查找代码（计费 `priceSnapshot.lookup`/`lookupPricing`、汇总
  exact/bare/suffix 三级索引 + 目录关联价两候选循环、目录展示 `pricingMap` +
  PricingModel/Name 手动回退）收敛为唯一深接口 `usage.PriceCatalog`
  （`price_lookup.go`：`BuildPriceCatalog(db, PriceCatalogOptions)` 构建，
  `Lookup(model, upstreamModel)` 解析）。统一解析链优先级：**目录关联价目 →
  上游模型名 → 入站模型名**（高优先级命中即返回，关联名未定价回退后续候选）；
  单个候选名匹配规则经 `PriceCatalogOptions.Loose` 区分——计费与目录展示仅精确
  匹配（保持既有计费口径不变），公开汇总启用宽松回退（精确 → bare 末段 →
  同 bare 后缀，同 bare 冲突按完整价目名字典序取首项）；`AliasEnabledOnly`
  供公开汇总只解析启用目录关联价（计费历来含停用目录）；`KeepPrice` 供公开
  汇总过滤非 USD 行与不可公开价目名（脱敏）。三处消费方语义变化：计费与公开
  汇总口径完全不变；目录展示改为与计费同快照同口径（`usage.LookupPrice`，
  关联价未定价时回退模型名精确匹配——旧实现关联价未定价直接不展示，与计费
  实际扣费口径不一致，现对齐）；公开汇总人民币折算改由 Go 侧 `roundCents`
  （先毫厘级取整再舍到分）与既有 SQL `ROUND(x,2)` 逐位同口径（规避 `x*100`
  的 FMA 丢位）。新增 `usage/price_lookup_test.go` 表驱动单测覆盖目录关联价
  优先、上游/入站/别名回退、bare/后缀边界、收录过滤、目录启停与缺失价目，
  及三处消费方一致性。
  前版 v1.94。**OAuth 账号密钥共享生命周期深模块与统一 Provider 注册表（B11+B12，纯重构）**：
  ① **共享深模块 `internal/oauthkey`**：chatgpt / claude 两包此前各自维护一份高度
  重复的 OAuth 生命周期骨架（加密 Bundle 读写、待完成登录会话表与 TTL/GC、按 keyID
  的 singleflight 令牌刷新去重、刷新退避 / 软过期 / 失败状态持久化与密钥冷却联动、
  EnsureFresh 与 401 强制刷新自愈、后端 URL 白名单校验），现沉淀为统一深模块——
  `Lifecycle`（刷新协调/退避/冷却/软过期/EnsureFresh/ForceRefresh/RefreshNow 主流程，
  供应商差异经 `Refresher.RefreshToken` 回调注入）、`SessionStore[T]`（泛型待完成
  会话存储：TTL 清理、单用户与全局上限淘汰、一次性消费与跨用户校验原语）、
  统一 `Bundle`（两家字段超集，chatgpt/claude 包内为类型别名，存量 value_enc
  解密兼容）。`chatgpt` / `claude` 瘦身为薄 Provider 适配层，仅保留协议特异部分
  （ChatGPT：Device Code + JWT 解析 + `chatgpt-account-id` + `PrepareRequest` +
  `UsageLimitReset` + `/codex/responses` 端点；Claude：远程授权码 PKCE + profile
  补齐 + `anthropic-beta`/Bearer 头）；
  ② **统一 Provider 接口与 Registry（消除跨包按 kind 分支泄漏）**：
  `oauthkey.Provider`（`Kind` / `DisplayName` / `IsBackendURL` / `BackendHint` /
  `ErrNotBackendURL` / `SupportsProtocol` / `ProbeShapes` / `EnsureFresh` /
  `ForceRefresh` / `RefreshNowWithClient` / `ApplyHeaders` / `PrepareRequest` /
  `AdjustEndpoint` / `UsageLimitReset` / `InspectMeta`）按 `key.Kind` 注册进
  `oauthkey.Registry`，relay（候选过滤 `filterUnsupportedKeys`/`filterForRelay`、
  出站头与 401 自愈、429 冷却解析）、probe（令牌解析、探测形态、出站头、端点拼接）、
  api（密钥列表展示、手动刷新、渠道绑定校验、导出导入令牌不迁移）全部经注册表
  统一分发，`relay`/`probe` 不再 import `chatgpt`/`claude` 包、不再出现
  `if kind == KeyKindChatGPT ... else if kind == KeyKindClaude` 散落分支
  （api 仅保留两个具体登录流 HTTP 路由入口）；新增第三个 OAuth 账号密钥供应商
  只需实现 Provider 并在启动装配处 `Register` 一行，无需修改 relay/probe/api。
  既有行为全部保持：`EnsureFresh`/`ForceRefresh` 返回统一 `Credential`（chatgpt
  Manager 的 `RefreshNow(ctx, key)` 两参签名保留）；新增
  `internal/oauthkey` 表驱动单测覆盖 singleflight 并发合并、退避与软过期保护、
  401 强制刷新自愈、pending 会话过期清理与上限淘汰、Registry 分发与不支持 kind。
  前版 v1.93（对应 PRD v1.5.98）。**隐私引擎 Fail-Closed 单点决策与请求头硬红线唯一权威定义（安全收敛）**：
  ① **Fail-Closed 决策单点化**：`privacy.Engine` 的「策略编译失败 / block 命中」决策收拢为
  单一口径——L1 `FilterHeaders` 此前在 `getCompiled` 失败时静默回落默认策略并放行（安全
  缺口），现改为返回阻断错误（签名 `FilterHeaders(userID, dst, src) (stripped, error)`），
  与 L2/L3 `ProcessRequestBody` 的策略异常拦截一致，relay 侧统一 503 绝不明文放行；
  L3 block 命中不再由 relay 二次判定 `res.Blocked`，而由 `ProcessRequestBody` 单点返回
  统一阻断错误（`BlockError`，`errors.Is(err, ErrBlocked)` 判定；`ErrBlocked` 由无引用
  死符号转为统一阻断锚点），relay `applyPrivacyRequest` 仅按错误类型翻译 400/503。
  默认 v2 全关闭策略正常编译，标准 Claude Code 请求 100% 原样透传，零影响；
  ② **请求头硬红线唯一权威定义**：relay `shouldStripForwardHeader`（`copyForwardHeaders`
  默认清洗）与 privacy `isHardForbiddenHeader`（L1 白名单 / `extraAllowedHeaders` 硬拒绝）
  双份重复维护漂移风险收敛为唯一导出定义 `privacy.IsHardForbiddenHeader`，relay 默认清洗
  与 L1 白名单共同消费同一份名单；新增 `privacy/failclosed_test.go` 表驱动单测覆盖策略
  损坏（非法 JSON/非法 action/非法正则）L1 与 L2/L3 一致 Fail-Closed、默认透传零影响、
  block 统一阻断错误与硬红线两种模式强制剥离。
  前版 v1.92（对应 PRD v1.5.97）。**统一转发编排核心（orchestrator）**：三条代理管线
  （chat/anthropic/gemini 核心管线、OpenAI Responses、completions/embeddings/images 透传）
  的「过滤 → 熔断旁路 → 密钥冷却切换 → 失败分类 → 状态结算」骨架收拢为唯一一处
  `relay.runRelay`（`orchestrator.go`），管线只保留协议 adapter（`relayPipe`）与失败分类
  （`failKind`）；透传管线经统一骨架获得此前缺失的密钥级换 key、渠道状态维护与末次来源
  标注（耗尽仍走固定文案）；编排核心脱离 `gin.Context`（`relayCall` 快照传递身份与
  溯源），可表驱动单测（`orchestrator_test.go`）。
  前版 v1.91（对应 PRD v1.5.95）。**标准客户端原样透传与失败切换错误隔离**：
  ① `privacy.Policy` 新增 `version`（`currentPolicyVersion = 2`），`DefaultPolicy` 与前端
  `web/src/pages/Privacy.tsx` `DEFAULT_POLICY` 默认关闭 L1/L2/L3，原样透传标准客户端请求头
  （`User-Agent`、`X-Stainless-*`、`x-app`、`anthropic-beta` 等）与 `metadata.user_id`（`FilterHeaders`
  仍强制剥离 `isHardForbiddenHeader` 与 `Connection` 动态头）；`getCompiled` 加载数据库旧版策略
  （`version < 2`）时自动平滑降级并回写为 v2 默认关闭策略，`SavePolicy` 写入 `version = 2` 以保留升级后
  的显式配置；
  ② `relay.buildUpstreamRequest` 在 `anthropic → anthropic` 同协议转发时通过 `appendAnthropicMessagesQuery`
  透传客户端查询参数（如 `?beta=true`，仅剔除 `key`/`api_key`）；
  ③ `relay` 与 `HandleOpenAIResponses` 在网络错误、HTML 拦截与流式首帧未提交分支清空过期 `lastStatus` /
  `lastBody` / `lastRetryAfter`，在 4xx/5xx 分支重置 `lastRetryAfter`，确保最终透传状态码、错误体、
  `Retry-After` 与 `[keyway·渠道·线路]` 标注严格来自同一次末次失败尝试。
  前版 v1.90（对应 PRD v1.5.94）。日志来源溯源：`logs` 表新增 `client_ip`、
  `user_agent` 列（AutoMigrate 平滑迁移，老记录空串）；`tokenAuth` 中间件在
  出站隐私头清洗之前快照 `c.ClientIP()`（gin 默认信任反代头 X-Forwarded-For /
  X-Real-IP，无反代头回退 RemoteAddr）与入站 `User-Agent`（`truncateUserAgent`
  截断 ≤512B，回退到完整 UTF-8 边界），经 `gin.Context`（`kw_client_ip` /
  `kw_user_agent`）传递，`submitLogWithError` 统一落库（成功与失败请求均记录，
  probe 探测不经该链路不写 logs）；`GET /api/logs` DTO 返回 `clientIp` /
  `userAgent` 并支持 `clientIp` 精确筛选（沿用用户隔离），CSV 导出新增「来源IP」列；
  日志页列表紧凑展示来源 IP（空显示 —），展开面板展示来源 IP 与可复制 User-Agent。
  前版 v1.89（对应 PRD v1.5.93）。新增公开只读模型汇总（§11.4），从同一数据库快照
  聚合价目、费用和渠道健康状态，按固定字段返回模型与 CLI 家族可用性。
  前版 v1.88（对应 PRD v1.5.92）。删除渠道与清理同用户令牌的 `channel_id`、`channel_ids_json`、
  `channel_order_json` 在同一事务中执行，保留 `restricted`。前端按当前渠道列表过滤历史引用后
  生成摘要和面板配置，保存时仍由后端校验归属。
  前版 v1.87（对应 PRD v1.5.91）。后端 `DefaultPolicy` 和控制台 `DEFAULT_POLICY` 同步启用
  L2 的 `stripMetadata` 以及 L3 的 `redact` 与 `restoreResponse`。环境和图片清洗只按用户选择启用。
  读取持久化策略时保留显式开关，不批量改写数据库。
  前版 v1.86（对应 PRD v1.5.90）。`internal/privacy/metadata.go` 在 L2 开启且
  `stripMetadata=true` 时处理顶层及直属 `metadata`。删除 `hostname/username/machine_id/installation_id`。
  对 `user/user_id/account_id/client_id/device_id/session_id/safety_identifier/prompt_cache_key`
  的非空字符串使用以实例主密钥计算的 HMAC-SHA256，按账号和字段名隔离，取前 128 位编码为十六进制。
  空值和非字符串标识删除。别名不进入 L3 还原表。更换主密钥会改变别名。同一账号的重复请求仍可按别名关联。
  `enhanced.preservePromptCacheKey` 默认关闭，仅作用于顶层缓存键。L2 不改动工具参数或
  `previous_response_id`。预览及审计分别用 `metadataStripped` 和 `metadataPseudonymized`
  返回字段路径，统计和响应头的元数据数量取两者之和。
  前版 v1.85（对应 PRD v1.5.89）。路由前过滤一次请求头并记录过滤数量。重试克隆过滤后的头，
  默认不传客户端的 `Accept-Language` 与 `Originator`。ChatGPT 后端所需的默认协议头仍由适配器生成。
  动态 JSON 字段用 `UseNumber` 保持精度。SSE 缓冲按候选、工具或文本片段索引隔离，结束时独立刷出。
  前版 v1.84（与 PRD v1.5.88 对应，**独立三层隐私保护模块 `internal/privacy`**——
  ① **L1 基础保护（`headers.go`，默认开启）**：请求头严格白名单 + 剥离客户端原 `User-Agent`、
  真实 IP、Cloudflare 访客头、客户端自定义设备标识头与 `Cookie`/`Origin`/`Referer`；
  ② **L2 增强保护（`enhanced.go`）**：清理 `metadata.user_id`/`user`/`safety_identifier`/
  `prompt_cache_key`，清洗 `system`/`instructions`/`systemInstruction` 环境行，纯 Go 无损剥离
  base64 JPEG（APP1 EXIF/XMP、COM 等）与 PNG（tEXt/zTXt/iTXt/eXIf/tIME）元数据块；
  ③ **L3 内容保护（`redactor.go`/`stream.go`/`audit.go`）**：按用户 HMAC 稳定占位符
  `{{TYPE_xxxxxxxx}}`（保 Prompt Caching）、跳过 `thinking` 签名块、支持 `redact`/`warn`/`block`
  与 `neverMask`/自定义词/正则、非流式 JSON 与 SSE 跨分片流式还原（含嵌套工具参数 JSON 内层转义）、
  内存 Vault 永不落盘、Fail-Closed 503 兜底；控制台新增 `/privacy` 与
  `/api/privacy/{policy,test,events,vault/clear}` 接口）。
  前版 v1.83（与 PRD v1.5.87 对应，**OAuth 安全加固、ChatGPT 设备码登录与 Claude 账号接入**——
  ① `relay.copyForwardHeaders` 剥离全部客户端真实 IP/反代头（`X-Forwarded-*`、`X-Real-IP`、
  `Forwarded`、`CF-*`、`True-Client-IP`、`Via`）与 `Cookie`/`Origin`/`Referer`/hop-by-hop 头；
  `httpx.safeCheckRedirect` 跨域剥离全部敏感头；`chatgpt.IsBackendURL` 收紧端口与
  `/backend-api/codex` 路径校验；`doRefresh` 修复漏写 `RefreshedAt`；`ForceRefresh`/
  `EnsureFresh` 遵守死令牌退避；`probe.ProbeKeys` 遵循渠道 `proxy_policy`；
  ② `internal/chatgpt` 新增 Device Auth（`StartDeviceLogin` / `PollDeviceLogin`，服务端按
  `interval` 节流轮询），登录与刷新支持公共代理/自定义代理出口（新增 `GET /api/proxies`）；
  ③ 新增 `internal/claude` 包（`kind=claude`，Claude Code 官方远程授权码 PKCE 流程、
  `EnsureFresh`/`ForceRefresh`、`Bearer` + `anthropic-beta: oauth-2025-04-20` 注入、
  `claude.IsBackendURL` 限制仅发往 `api.anthropic.com`）；详见 §10.5）。
  前版 v1.82（与 PRD v1.5.86 对应，**Gemini 流式兼容性**。原生入站过滤 SSE 注释，
  停发网关保活和超时注释，详见 §7）。
  前版 v1.81（与 PRD v1.5.85 对应；**图片生成透传**——`registerRelay` 新增
  `/images/generations`，复用 `HandleOpenAIPassthrough`，无流式与用量解析）；
  前版 v1.80（与 PRD v1.5.84 对应；**Gemini CLI 接入**——新增 `/v1`、`/v1beta` 的
  原生模型方法，沿用透明转发、网关令牌路由及流式检测，详见 §7）；
  前版 v1.79（与 PRD v1.5.83 对应；**渠道出站策略**——channels 新增 `proxy_policy`
  列（`auto` 直连优先 / `proxy_first` 代理优先直连兜底 / `proxy_only` 仅代理），
  `proxyman.Paths` 按策略展开路径集合，relay 与 probe 共用；仅代理未配任何代理时
  API 校验拒绝；详见 §5.4）；
  前版 v1.78（与 PRD v1.5.82 对应；**ChatGPT 账号接入加固**——渠道绑定校验与出站
  兜底防令牌外泄（`chatgpt.IsBackendURL`）、刷新读库最新令牌 + 后台执行 + 失败退避、
  订阅额度 429 按重置时间冷却、边缘拦截 HTML 归线路、导出导入不迁移令牌；详见 §10.5）；
  v1.77（与 PRD v1.5.81 对应；**ChatGPT 账号登录接入**——keys 新增 `kind` 列
  （`api` 存量默认 / `chatgpt` OAuth 账号），chatgpt 密钥 `value_enc` 存加密 JSON
  {access_token, refresh_token, account_id, plan, expires_at}；新增
  `internal/chatgpt` 包（PKCE 授权链接生成、令牌交换/刷新、JWT claim 解析、
  singleflight 惰性刷新 `EnsureFresh`，端点与 client 常量对齐 codex-rs）；relay
  `sendUpstream` 按 kind 解析有效 access_token 并注入 `chatgpt-account-id`，
  responses 管线对 chatgpt 渠道补 `store:false`（仅缺省时），其余头原样透传
  **不做指纹伪装**（v1.5.80 指纹伪装已回退，透传即真实客户端指纹）；probe 自动
  预热/矩阵跳过 chatgpt 渠道（省订阅额度），逐密钥测试解析有效令牌验证连通；
  API 新增 login/start、login/complete、keys/:id/refresh 三端点；详见 §10.5）；
  前版 v1.76：与 PRD v1.5.79 对应；**费用估算按人民币显示**——新增用户侧会话接口
  `GET /api/exchange-rate`（当前生效 USD→CNY 汇率 + mode/source/updatedAt 元信息，
  `usage.CurrentUsdCnyRate` 与计费同源、缺省回退 7.2）；前端新增 `web/src/currency.tsx`：
  货币上下文（localStorage `kw-currency` 记忆，默认 CNY）+ 汇率模块级单次拉取缓存
  （失败回退 USD 展示）+ `CurrencyToggle`（antd Segmented，统计页工具条与管理员
  统计 Tab 各一处）；`Money` 组件 cost 口径随上下文按汇率折算（`fmtCostParts` 增
  货币符号参数，低于下限时 `<¥0.0001`），price 口径恒 USD；仅展示层折算——存储/
  统计/CSV 口径不变）；
  前版 v1.75：与 PRD v1.5.78 对应；**错误透传可识别**——`respondRawOrConverted`
  增 `retryAfter/src/fused` 参数：① 上游 429/503 的 Retry-After 头透传（此前
  c.Data 只写状态码+体，头被丢弃，Agent 只能按默认策略盲退避）；② chat/responses
  两管线各失败分支（网络错误/HTML 回退/密钥级 429/5xx/流式未提交）记录最后一次
  失败尝试的来源 `attemptSrc`（渠道名·线路 host）与熔断态（`view.Open`——唯一候选
  旁路/半开试探时为真），透传前 `annotateUpstreamError` 仅对 JSON 对象的
  error.message/顶层 message 加前缀 `[keyway·渠道·线路(·熔断中)]`（UseNumber 保
  数字精度；非 JSON/无 message 原样返回，不破坏透传语义）；「全部上游不可达」502
  消息同前缀；errannotate_test.go 覆盖三种 JSON 形状、六类保持原文路径、Retry-After
  空头不写）；
  前版 v1.74：与 PRD v1.5.77 对应；**统计时间筛选修复**——新增 `web/src/statsRange.ts`
  的 `useStatsRange`：localStorage key `kw-stats-range` 存 `{start,end}`（YYYY-MM-DD），
  读取校验字符串/日期合法且 start≤end，否则回退默认近 7 天；Stats 页与管理端统计 Tab
  共用。区间分隔箭头保持 antd 原生（字体箭头/自绘 SVG 尝试均回退）；真正问题是
  **水平不居中**：antd 日期输入 flex:auto 等分拉伸 + 文本左对齐，箭头偏右——CSS 收缩
  `.ant-picker-input`（flex:none, width:auto，input 10ch）使两侧间距对称；另补
  `.ant-picker-range-separator` display:inline-flex（antd 的 align-items 原本不生效）
  与 input min-width 72px 防窄屏压缩；标题操作区 `<Space>` 改 `page-actions`
  （可换行））；
  前版 v1.73：与 PRD v1.5.76 对应；**关联价目下拉超出弹窗修复**——去掉
  popupMatchSelectWidth=false（下拉恢复输入框等宽、不溢出弹窗），候选模型名
  flex+overflowWrap 换行完整显示）；
  前版 v1.72：与 PRD v1.5.75 对应；**价目同步只保留官方厂商条目**——解析层白名单
  `officialModelsDevProviders`（28 家厂商 provider id）与 `officialLiteLLMProviders`
  （19 个 litellm_provider），聚合商/云托管/订阅计划排除；`upsertRemote` 增清理：
  source 为远程但不在收录集且未被目录关联 → Delete（`Result.Pruned` 计数），
  manual/import 永不删除；测试补 LiteLLM openrouter/bedrock 剔除、models.dev kilo
  剔除与清理路径断言）；
  前版 v1.71：与 PRD v1.5.74 对应；**关联价目点选卡顿修复**——`pricingModelOptions`
  改手动过滤（`filterOption={false}` + `onSearch` 本地包含匹配）+ `slice(0, 50)` 截断，
  候选价格摘要用 `fmtPrice` 纯文本替代 Money 组件实例（9k+ 条全量构造组件节点
  是卡顿根因）；openCreate/openEdit 清空 `pmSearch`）；
  前版 v1.70：与 PRD v1.5.73 对应；**长模型名显示不全修复**——CatalogPrice
  「价格模型」行 whiteSpace normal + overflowWrap anywhere，单价列去 230 限宽；
  关联价目候选 AutoComplete popupMatchSelectWidth=false + 去 ellipsis）；
  前版 v1.69：与 PRD v1.5.72 对应；**价目表被关联条目置前**——恢复目录关联排序：
  `catalogNames` 集合改按 `pricing_model || name`（被关联的价目条目名）判定，
  修正旧实现按目录名匹配的偏差；仍不打「目录」标签，提示
  admin.linkedFirstNote）；
  前版 v1.68：与 PRD v1.5.71 对应；**目录表单「模型名」改纯输入，价目表移除目录标注**——
  目录与价目是单一映射关系（目录名 → pricing_model → 价目条目），映射只在目录侧表达：
  新增弹窗「模型名」从价目表点选 AutoComplete 改纯 Input（`priceOptions` 候选与
  `catalogPickPlaceholder` 等随删），「关联价目」点选下拉保留（来源标签 + 价格摘要）；
  PricingTab 移除 `catalogNames` 状态、目录置前排序与「目录」标签，恢复纯模型名排序，
  搜索 + 来源筛选不变）；
  前版 v1.67：与 PRD v1.5.70 对应；**同步恢复自动新增，全量 upsert**——
  `refreshLinked` 替换为 `upsertRemote`：远程条目缺失即 Create（Currency=USD、
  source 记命中源），已存在的远程来源条目与目录关联条目刷新四档价+source，
  manual/import 且未关联的条目跳过（不覆盖不删除，同步永不删除）；
  `Result` 改 {added, refreshed}（missing 概念随自动新增消亡），启动日志与管理页
  提示同步改版（admin.syncAdded/syncRefreshed）；`TestSyncUpsertRemote` 覆盖
  新增/远程刷新/关联人工条目转源/人工未关联保护四路径；存量 3298 条 manual
  条目由运维删除（含 z-ai/glm-5.2、z-ai/glm-5.3，删除前 JSON 备份），重启同步
  全量灌入双源条目）；
  前版 v1.66：与 PRD v1.5.69 对应；**双源合并优先级翻转**——models.dev 先到先得
  （官方文档口径优先），LiteLLM 补缺名/裸名：v1.5.67 沿用 LiteLLM 优先导致目录关联名
  全部先命中 LiteLLM（11/11），models.dev 来源筛选恒空、关联候选只见 LiteLLM；
  合并抽 `mergeSources(dst, src)`（dst 既有名不被 src 覆盖）并补
  `TestMergeSourcesPriority`。**存量来源回填**：store.Open 幂等
  `UPDATE model_pricing SET source='manual' WHERE source=''`（与 tokens restricted
  回填同风格——老同步/手工/种子混杂无法区分，按「价目表增长由管理员控制」语义
  统一记手工；远程同步/管理端编辑按实际来源覆盖）；
  前版 v1.65：与 PRD v1.5.68 对应；**价目条目标识来源 + 按来源筛选**——
  `model_pricing` 新增 `source` 列（AutoMigrate 自动补列，存量空串）：`ModelPrice`
  增 `Source` 字段由解析器写入（LiteLLM/models.dev），`refreshLinked` 刷新时随四档
  单价一并覆盖；`PUT /pricing/:model` 来源服务端裁定——仅接受 `import`，其余
  （含伪造远程源名）强制 `manual`；管理页价目表条目显示来源标签（手工/导入灰标、
  远程源紫标），筛选栏新增来源 Select（全部/LiteLLM/models.dev/手工/导入），
  前端 JSON 导入显式传 `source: 'import'`；`TestE2E价目表CRUD` 补白名单断言）；
  前版 v1.64：与 PRD v1.5.67 对应；**价目同步源 OpenRouter → models.dev**——
  OpenRouter 是转售价且 api.json 结构偏 API 响应，换 models.dev
  （`https://models.dev/api.json`，cost 字段直为 USD/百万 token 免换算，价格取官方
  文档口径）：`parseModelsDev` 解析 provider → models 两层 map，条目名
  `provider/model`（如 `anthropic/claude-sonnet-4-5`），过滤输入输出模态均含 text
  且输入输出价均大于 0，缓存价 0/缺失归 NULL；双源合并与同步语义不变
  （LiteLLM 先到先得，models.dev 补缺名；只刷新目录关联条目）。实测解析 6971 条；
  `TestParseModelsDev` 覆盖模态过滤/零价剔除/缓存 NULL，`TestSyncedAtRoundTrip`
  断言 sources 为 LiteLLM + models.dev）；
  前版 v1.63：与 PRD v1.5.66 对应；**修复 anthropic 透传 usage 嗅探缺失**——
  `sniffUsage` 补 anthropic 三种结构：非流式顶层 usage、流式 `message_start` 的
  `message.usage` 与 `message_delta` 顶层 usage（新增 `anthropicSniffUsage` 形状 +
  `mergeUsage` 字段级非零合并，归一口径复用 `NormalizeAnthropicUsage`：总输入=
  input+cache_read+cache_creation）；此前 anthropic 同协议透传 usage 全落本地估算
  兜底、缓存字段恒 0（费用按全价高估 ~2×）；`TestSniffUsageAnthropic` 覆盖
  非流式/流式合并/openai 与 responses 回归）；
  前版 v1.62：与 PRD v1.5.65 对应；**同步去除补缺，删除永久生效**——补缺无删除记忆，
  价目表删掉的条目（含关联条目）会被按"缺失"补插回来。按管理员决策移除补缺：
  `SyncRemote` 双源合并（LiteLLM 先到先得）后只调 `refreshLinked`——被
  `linkedPricingModels`（catalog_models.pricing_model 去重集）引用的**已存在**条目
  Updates 四档单价为网络最新价，不 Create 任何条目；`Result` 改为
  {refreshed, missing}（missing = 关联名不在价目表计数提示，删除 litellmAdded/
  openrouterAdded/skippedExisting）；管理页提示 admin.syncRefreshed/syncMissing；
  `TestSyncRefreshLinked` 断言 刷新1/缺失1/总数不变）；
  前版 v1.61：与 PRD v1.5.64 对应；**计价只按目录关联 + 关联价目定时网络刷新**——
  ① `priceSnapshot` 增 `alias map[string]string`（目录名→关联价目名）与
  `lookup(model, upstream)`：**关联价优先于上游名/裸名直查**（v1.5.63 的"裸名优先只补缺"
  与预期相反，现命中关联即按关联价，关联名未定价才回退 `lookupPricing`），
  `ComputeCost` 与统计价目补算同走 `snap.lookup`；② 同步语义改「补缺 + 关联条目刷新」：
  `applyMissing` 返回 (added, refreshed, skipped)，被 `linkedPricingModels`
  （catalog_models.pricing_model 去重集）引用的已存在条目按网络最新价 Updates 四档
  单价，其余跳过，缺失补插；`Result.Refreshed` 新字段 + 管理页同步提示
  admin.syncRefreshed；顺带修复 `SkippedExisting` 从未赋值恒 0；
  `TestCatalogAliasPricing` 重写断言（关联 > 裸名/上游名）、新增 `TestApplyMissingRefresh`）；
  前版 v1.60：与 PRD v1.5.63 对应；模型目录**「关联价目」参与计价**——
  `pricingSnapshot` 重建时 `applyCatalogAliases`：`catalog_models.pricing_model`
  非空且 ≠ 目录名、目录名未直接命中价目表、关联名命中 → `table[目录名] = 关联名价目`
  （只补缺不覆盖，裸名人工条目优先）；写入时快照与统计价目补算同口径，历史未定价行
  自动按关联价补齐；目录新增/编辑/删除显式 `InvalidatePricingCache`（60s TTL 兜底）；
  `TestCatalogAliasPricing` 覆盖别名计价/裸名优先/关联未定价/上游名直接命中优先）；
  前版 v1.59：与 PRD v1.5.62 对应；**移除内置价目种子**——删除 `store/pricing.go`
  种子清单与 `store.Open` 的 `seedModelPricing` 调用：种子按"冲突跳过"每次启动重插，
  价目表删掉的条目（模型目录改名后的老模型价等）重启即复活。价目来源只剩手工录入/
  JSON 导入/远程同步（StartSyncLoop「只补缺」不变），新部署价目表为空、费用显示
  未定价，需同步/导入/录入；`TestPricingSeed` 改为 `TestPricingNoReseed`（新库为空、
  手工条目重开保留、删除后重开不补回））；
  前版 v1.58：与 PRD v1.5.61 对应；统计**移除按推理强度分组**——`usage.Stats`
  删 `ByEffort` 字段，`QueryStats` 删 `group("reasoning_effort")` 与价目补算
  recompute 的 byEffort 维度（补算 Select 一并去掉 reasoning_effort），统计 CSV
  删「推理强度」行，前端 `StatsResponse.byEffort`、统计页/管理页「按推理强度」
  Card 与 i18n stats.byEffort/stats.effort 全部移除，用户页「按密钥」表改独占
  整行；`logs.reasoning_effort` 落库、日志页展示与 `stats.recent` 强度标识
  保留，effort E2E 测试改为仅断言落库）；
  前版 v1.57：与 PRD v1.5.60 对应；新增**通用通知中心**——前端派生结构不落库：
  `components/NotificationCenter.tsx` 提供 Provider（通知生成器 + 已读集合）与
  NotificationBell（Badge dot 铃铛 + Popover 面板）；当前唯一通知类型 =
  模型目录启用模型 ∖ 本人渠道模型并集（id 取排序模型名集合，内容变化即换 id 驱动
  红点重现），已读按用户存 localStorage（`kw-notify-read-<uid>`，打开面板即全部
  已读并修剪已失效 id）；`emitNotificationsRefresh` 事件供绑定保存后即时重算；
  模型页支持 `?tab=catalog` 直达目录 Tab，顶部提示加「去添加」按钮）；
  前版 v1.56：与 PRD v1.5.59 对应；① 日志页展开图标重做——`expandable.expandIcon`
  自定义旋转 chevron（边框方块 + `--kw-*` 主题变量，展开旋转 90° 着主题色）；
  ② `stats.recent` 补 `reasoningEffort`（LatestUsage 增字段 + SQL COALESCE
  reasoning_effort），统计页最近生效流量模型旁紫色小标签展示）；
  前版 v1.55：与 PRD v1.5.58 对应；① 日志页行展开——主表 8 列，线路/via、上游
  模型、协议、推理强度、密钥名（listKeys 映射）、完整错误（copyable）移入
  `expandable.expandedRowRender`；② 渠道页熔断显示区分半开——`cooldownUntil ≤
  now` 的行（半开派生态）标签换橙色「待试探」，明细时间行改「冷却已到期，
  下一请求放行试探」，恢复按钮保留（手动恢复走完整组合计划，与单组合试探
  语义不同）；
  前版 v1.54：与 PRD v1.5.57 对应；日志页列布局瘦身——路径并入线路列
  （LineUrl 的 via 参数）、协议/推理强度并入模型列（模型名下弱化小标签）、
  首字节/总耗时合并「耗时」列（`首 x · 总 y`）、时间列 170→150，13 列变 9 列，
  固定列总宽 ~1000px 常规屏免横向滚动，极窄屏保留横向滚动兜底）；
  前版 v1.53：与 PRD v1.5.56 对应；日志页三处修正——① 每页条数选择器生效：
  `Logs.tsx` 的 pageSize 原硬编码 20、antd onChange(page,size) 的 size 被忽略，
  现为状态随选择器更新（20/50/100）并回第 1 页；② 状态列对 200+错误摘要
  （流内失败）红染；③ 「仅失败」快捷筛选：`usage.LogQuery.FailedOnly`
  （`WHERE error IS NOT NULL AND error != ''`，跨状态码），`GET /api/logs?
  failed=1`，与渠道/模型/状态码筛选叠加，切换回第 1 页；中英文案
  logs.allLogs/failuresOnly 同步）；
  前版 v1.52：与 PRD v1.5.55 对应；**错误率统计口径修正**——流内失败（v1.5.54 起记
  200 + error 摘要）原被 `status_code < 400` 判成功，错误率 0% 与熔断开闸自相矛盾；
  现三处同口径改为 `status_code >= 400 OR error IS NOT NULL` 计错误
  （`usage.QueryStats` 汇总与分组、`usage.QueryLinks` 的 ok 判定——links.go 的 ok
  另加 `AND error IS NULL`），最近生效流量取 `status_code < 400 AND error IS NULL`
  （同组合回退最近成功行）；CSV 导出复用 QueryStats 自动生效；
  前版 v1.51：与 PRD v1.5.54 对应；新增**流式失败检测与切换**——`relay/streamguard.go`
  帧分类器（错误帧=JSON 带 `error` 对象 / `type=="error"`；终止标记=chat `[DONE]`、
  anthropic `message_stop`、responses `response.completed/failed/incomplete/cancelled`）
  + `streamTracker` 透传结局追踪 + `peekFirstData` 首帧窥探（提交 200 头前读首帧，
  错误帧/零数据终止/首帧超时（复用 `KEYWAY_IDLE_STREAM_TIMEOUT_S`，经 `time.AfterFunc`
  关闭 body 解除阻塞）→ 不提交、按上游失败换下一组合，无损切换）；`streamResponse`
  重构为先窥探后提交、窥探缓冲经既有行循环写出，结局（正常/流内错误/异常终止/客户端
  断开）经 `recordStreamOutcome` 记账——正常 `RecordSuccess`，流内错误与异常终止
  `RecordFailure`，客户端断开不计；chat（按上游方言 chat/anthropic）与 responses
  （dialectResponses）两管线接线，失败尝试逐条落日志（502 + 流内错误摘要）；
  前版 v1.50：与 PRD v1.5.53 对应；新增**推理强度维度**——`relay/handlers.go`
  `reasoningEffortOf` 在三管线入站解析：chat 顶层 `reasoning_effort`、Responses
  `reasoning.effort` 取原值、anthropic `thinking.budget_tokens` 归一 `thinking:N`，
  经 `gin.Context`（kw_effort）传递，`submitLogWithError` 落 `logs.reasoning_effort`
  列（AutoMigrate，未开启 NULL，历史行统计归 `-`）；失败尝试日志同样携带。统计
  `QueryStats` 新增 `byEffort` 分组（group("reasoning_effort")，价目补算
  recompute 同步按维度合入）；`GET /api/logs` DTO、日志/统计 CSV 导出、前端
  日志页列（Tag 展示，NULL 显示 -）与统计页/管理页「按推理强度」分组表（用户页
  与按密钥并排两列布局）同步；i18n 新增 logs.reasoningEffort、stats.byEffort、
  stats.effort 中英文案；
  前版 v1.49：与 PRD v1.5.52 对应；管理页统计**补齐按渠道维度表**——后端
  `usage.QueryStats` 的 `byChannel` 分组（含价目补算 `mergeCost(st.ByChannel)` 与
  `applyIDNames` 渠道名显示，已删除渠道回退 `#id`）与管理端 CSV 导出本就具备，
  用户侧统计页（Stats.tsx）也已渲染；管理页 Admin.tsx StatsTab 此前只渲染
  byUser/链路状态/byModel，全员渠道维度（含公共默认渠道）的费用分布不可见。
  现在按用户表后新增「按渠道」Card，复用 groupColumns（请求数/tokens/费用/
  错误，列可排序）与既有时间窗；无后端改动，纯前端补渲染；
  前版 v1.48：与 PRD v1.5.51 对应；失败切换新增 **402 计费限额耗尽**（FR-K4
  扩展）——上游 402 是中转/聚合型网关的计费限额语义（OpenRouter insufficient
  credits、Team weekly spending limit 类；官方 API 配额耗尽走 429 不用 402），
  旧实现落入「其他 4xx 透传」：原样回客户端、不换 key、不计熔断，限额耗尽的
  渠道被持续打到。现提取 `keyLevelStatus`（401/402/403/429）为密钥级错误：
  chat/responses 管线换 key 重试并对该 key 设长冷却（`keyErrorCooldown`：
  429 按 Retry-After 缺省 `KEYWAY_KEY_COOLDOWN_S`，402 按
  `KEYWAY_QUOTA_COOLDOWN_S` 默认 3600s、≤0 回落 3600——限额多为天/周级，
  短期重试同一把 key 必然失败），渠道组合耗尽由段落统一计熔断失败后换下一
  渠道；透传型管线（completions/embeddings）402 经 `recordUpstreamOutcome`
  计熔断失败（同 401/403/429 口径）。顺带修复 responses 管线熔断 last_error：
  密钥级错误/5xx 分支此前不写 lastErr，段落耗尽时错误摘要缺失或沿用网络错误
  旧值，现统一记录末次失败摘要（对齐 chat 管线 segErr 与 v1.5.46 ⑤）。
  测试：402 换 key（chat，单渠道双 key 同上游按 Authorization 区分）+ 402 切
  渠道（responses，Team weekly spending limit 场景复现）e2e，断言密钥长冷却/
  最近错误与逐次尝试日志（failover_test.go）；
  前版 v1.47：与 PRD v1.5.50 对应；新增**用户配置导出/导入**（FR-BK1~BK5）——
  `internal/api/backup.go`：`GET /api/config/export?secrets=1|0` 导出本人密钥池/
  渠道/令牌快照为明文 JSON 附件（完整模式解密包含密钥值/令牌明文/个人代理地址，
  纯结构不含任何明文）；文件契约 version=1：`app/format/version` 头自描述，密钥以
  **名称**为引用键（每用户内唯一、跨实例可读），渠道以**文件内 id**（导出时 DB id）
  为引用键，已吊销令牌不导出。`POST /api/config/import` **合并导入**（单事务，
  硬错误整体回滚）：同名密钥复用不覆盖值；渠道/令牌一律新建（同名加序号后缀
  c1 → c1(2)）；密钥绑定按名称重映射（悬空丢弃）；全部密钥悬空的渠道以草稿
  （停用）导入；令牌含明文按明文重建（跨实例迁移 Agent 零改配，key_hash 全局
  唯一——重复导入或他人持有同值令牌跳过），无明文随机签发；渠道绑定按文件内
  id 重映射（被跳过的渠道引用丢弃，≤20）。**同名一律跳过复用**（密钥/渠道/令牌），
  重复导入幂等不产生副本；渠道同名跳过时仍建立 id 映射（令牌绑定落到现有渠道）。
  条目级问题跳过并计入 result.warnings；4MB 上限 + UTF-8 BOM 容错。
  前端 `BackupModal`（用户菜单入口，i18n backup 模块）双页签：导出模式单选 +
  明文警示 + blob 下载；导入上传 + 结果计数（密钥新建/复用、渠道新建/复用/草稿、
  令牌新建）与注意事项清单。测试：双模式导出、跨实例迁移（旧令牌零改配请求
  成功）、同实例合并（同名复用/跳过、幂等无副本）、纯结构草稿导入与重复导入
  幂等、非法文件 400 的 e2e；
  前版 v1.46：与 PRD v1.5.49 对应；链路状态分级与分组视觉修订——①**质量分级
  只看错误率**（可靠性）：优 <5%、良 <20%、差 ≥20%，样本 <5 次不评级，熔断单独
  分级；原"优 = 错误率 <5% 且 ≤1.5× 模型内最优"令可靠性与速度互相拉踩
  （0% 错误率高延迟会低于 1% 错误率低延迟），现速度对比独立放在延迟列（相对
  模型内最优的倍数 ×N.N 与着色，基准仍排除快速失败渠道）；②模型分组改为
  **分组头行**（首列 colSpan 横跨整行：模型名 + 渠道数/尝试数/组内错误率，
  `.links-group-header` 主题变量背景 + 左侧竖条 + 上下边框，替代原 rowSpan
  合并单元格，组间分割一目了然）；
  前版 v1.45：与 PRD v1.5.48 对应；链路状态改为**同模型对比视图**——原平铺表
  无对比意义。`LinksTable` 按模型分组：组内渠道按质量排序（未熔断在前 → 错误率
  升序 → 延迟升序，熔断沉底），模型按窗口内总尝试数降序；模型列 rowSpan 合并。
  新增质量分级（优/良/差/熔断/样本不足，颜色编码）：优 = 错误率 <5% 且平均延迟
  ≤1.5× 模型内最优、良 = <20% 且 ≤3×、差 = 其余、样本 <5 次不评级；延迟基准
  取模型内样本充足（≥5 次）且错误率 ≤10% 组合的最小平均延迟——快速失败的渠道
  （高错误率低耗时）不会成为基准；延迟列着色并显示相对倍数（×N.N）；样本充足
  且组内第一的组合标注「最优」；熔断分级悬停含失败次数/下次试探/最近错误。
  纯前端改造，API 与数据口径不变）；
  前版 v1.44：与 PRD v1.5.47 对应；新增**渠道×模型链路状态**（FR-B7）——统计页
  「链路状态」与管理端全局视角。`usage.QueryLinks` 按（channel_id, model）GROUP BY
  logs 聚合窗口内的全部**上游尝试**（v1.5.42 起逐次尝试各记一条，口径与统计一致：
  失败切换的中间尝试计入），输出请求数/成功数/错误率/平均耗时/最近尝试；
  API 层 `linksResponse` 补渠道名（管理端另补所有者用户名）并叠加
  `breaker_states` 当前熔断快照——**熔断中的组合即使窗口内零尝试也补零行展示**
  （熔断的本意就是无流量，状态可见性不依赖流量）；渠道已删的行剔除。
  权限口径：`GET /api/stats/links`（本人渠道，统计页）与
  `GET /api/admin/stats/links`（全量渠道 + 所有者列，管理端全局视角——多租户
  BYOK 下渠道是租户私有资产，全量明细仅管理员可见）。前端共用
  `LinksTable` 组件（渠道/模型/请求数/错误率/平均延迟/最近请求/熔断列，熔断列
  Tooltip 含失败次数、下次试探时间与最近错误，管理端多一列所有者），随统计页
  时间窗联动。测试：QueryLinks 聚合单测（尝试口径/错误率/平均耗时/用户隔离/
  全员口径/时间窗）+ e2e（用户只见自己渠道、管理端全量含所有者、熔断叠加与
  零尝试补行、渠道删除后不可见）；
  前版 v1.43：与 PRD v1.5.46 对应；熔断器与按需预热评审修复。① `RecordFailure`
  退避进度以 DB 行 fail_count 为准推进（max(行+1, 本地计数)，乐观锁 + 重试防并发
  丢失更新，首次落行 OnConflict DoNothing）——重启后本地计数归零不降级已持久化
  的进度、不缩短既有冷却；② `ClaimHalfOpen` 先读行再原子认领，冷却顺延到**下一
  退避档**（与试探失败后 RecordFailure 写入值一致），非计入型收尾（如 400 透传）
  不回退进度；③ 预热 `saveResults` 拆出 updateChannel 开关——宽松判定只落
  line_stats，不误刷渠道 last_ok_at（线路通 ≠ 渠道健康），「测试渠道」严格判定
  才更新渠道级字段；④ `MaybeWarmup` 前置校验（无模型/无线路）不消耗节流窗口；
  ⑤ completions-embeddings 管线熔断 last_error 记末次失败摘要；⑥ 新增
  `PruneModels`：渠道改配移除模型后清理其熔断行与计数（默认渠道承接任意模型，
  调用方不清理）；⑦ breaker.New 上限低于基础冷却时 clamp 到基础冷却。测试：
  重启不降级/认领退避档/上限收敛/PruneModels 单测 + 改配清理 e2e，预热断言改为
  不刷 last_ok_at）；
  前版 v1.42：与 PRD v1.5.45 对应；新增**渠道×模型熔断器**与**按需线路预热**
  （移除定时探测循环）。熔断器 `internal/breaker`：`breaker_states` 表（复合主键
  channel_id+model）只保存熔断中的行（无行 = 关闭），低于阈值的连续失败计数在
  引擎内存（mutex map，重启清零）。relay 三条管线（chat `relay()` / responses /
  completions-embeddings）以 `breakerView` 在生成尝试计划前查询候选渠道熔断状态：
  熔断且冷却未到期 → 整渠道跳过；冷却到期（半开）→ 仅放行首个组合并标记
  `trial`，执行时经 `ClaimHalfOpen` 原子认领（`UPDATE ... WHERE cooldown_until
  <= now` 顺延一个周期，认领失败即跳过该渠道，保证半开单飞且不消耗高优先级
  渠道持续成功时的试探窗口）；**全部候选熔断 → 旁路**（返回 nil view，行为与
  无熔断一致，可用性优先，旁路期间真实流量成功同样关闭熔断）。失败记录按
  「渠道分段耗尽」粒度：一个请求把该渠道该模型组合全部尝试耗尽 →
  `RecordFailure` 一次（连续 N 次达阈值 3 即熔断，冷却 600s 失败指数退避 ×2
  上限 3600s）；请求以 2xx/3xx 收尾、半开试探成功或「测试渠道」探测成功 →
  `RecordSuccess` 关闭；404 与透传型管线的 401/403/429 直接计失败（404 为
  模型维度故障形态），其余 4xx 不计。API：`GET /api/breakers`（本人渠道熔断
  明细）、`POST /api/breakers/reset`（手动恢复，model 空 = 整渠道；删除渠道
  联动清理）；前端渠道列表新增「熔断」列（红标 + Popover 明细 + 单个/全部
  恢复）。**定时探测循环移除**：`probe.Engine` 不再有 Start/scanOnce，多线路
  优选改为**按需预热**（`MaybeWarmup`，relay.plan 对参与尝试的渠道触发）：
  line_stats 缺失或超过 3 个 `KEYWAY_PROBE_INTERVAL_MIN` 周期（默认 30 分钟，
  0=关闭）时异步补一次线路质量探测——每线路×路径一个最小请求（渠道首个模型），
  `probeOne` 新增 loose 语义：任意 <500 非 HTML 响应记通并取延迟（4xx 是模型/
  密钥维度问题）；有流量渠道按流量节拍保鲜、无流量零成本，next map 节流防并发
  重复；「测试渠道」按钮保留全矩阵诊断（模型回退 + 严格判定），成功联动关闭
  熔断。环境变量：`KEYWAY_BREAKER_FAIL_THRESHOLD`=3、
  `KEYWAY_BREAKER_COOLDOWN_S`=600、`KEYWAY_BREAKER_COOLDOWN_MAX_S`=3600。
  测试：breaker 单测（阈值/退避封顶/半开认领单飞/手动恢复/模型隔离，注入
  时钟）+ e2e（跳过/模型维度/旁路/半开单组合试探与切回/探测恢复/手动恢复
  与越权/Responses 管线）+ 预热单测（宽松判定/节流与开关））；
  前版 v1.41：与 PRD v1.5.44 对应；统计**按令牌筛选**——`usage.QueryStats` 追加可选
  `tokenID` 参数，在基础条件上叠加 `token_id = ?`，汇总/分组（byChannel/byModel/byKey/
  byUser）/未定价补算（复用 base 闭包）/最近生效流量（recent 子查询单独追加）全部限定
  到该令牌；`logs` 表补建 `idx_logs_token(token_id, created_at)` 索引（store.go
  `ensureLogsIndexes`，与 channel/key 同构）；API 层 `queryTokenID` 解析可选 `tokenId`
  查询参数，`GET /api/stats`、`/api/stats/export`、`GET /api/admin/stats`、
  `/api/admin/stats/export` 四端点生效（管理页 UI 一期未提供入口）；前端统计页
  （`pages/Stats.tsx`）时间窗旁新增令牌下拉（`listTokens` 数据源，含已吊销令牌并标注），
  选中后刷新查询；`StatsRange` 类型新增 `tokenId`；i18n 新增 `stats.token`；
  用户视角 user_id 与 token_id 双条件叠加，传他人令牌 id 天然查不到数据；
  测试覆盖「按令牌过滤汇总/分组/recent + 跨用户隔离 + 管理员按令牌下钻」；
  前版 v1.40：与 PRD v1.5.43 对应；渠道/模板列表**直接展示模型列表**——新增共享
  组件 `web/src/components/ModelTags.tsx`：行内平铺前 5 个模型 Tag，超出部分收进
  「+N」Tag 的 Popover（标题显示总数，内容区 maxWidth 360 / maxHeight 280 滚动
  浏览全部），适配模型较多的渠道；渠道列表（`pages/Channels.tsx`）新增「模型」列，
  管理员模板列表（`pages/Admin.tsx` TemplatesTab）「模型数」数字列改为模型列表，
  两者复用同一组件；i18n 新增 `common.allModelsCount`，移除弃用的
  `admin.modelCount`；
  前版 v1.39：与 PRD v1.5.42 对应；请求日志**逐次上游尝试各记一条**——修复失败
  切换只记最后一条失败日志的问题：旧实现中间渠道的失败不留痕，排障时无法判断
  "哪些渠道被尝试过"（channel_id 显示的是最后一次尝试的渠道，有误导性）；现
  chat / responses / completions-embeddings 三条管线（`relay/handlers.go`）在每个
  失败组合发生时即调 `submitFailureLog` 落一条失败日志，错误摘要复用探测的
  `probe.UpstreamErrorSummary` 解析上游响应体 message（`上游 %d：message` 同
  格式），网络错误记 502、HTML 回退记 502 + 端点不存在；最终成功另行一条；
  统计口径随之变为真实上游请求次数；测试覆盖「3 条线路失败 + 1 成功 = 4 行日志
  （含错误摘要与渠道归属）」；
  前版 v1.38：与 PRD v1.5.39 对应；失败切换**预算改为按渠道粒度**——修复
  attempt 预算跨渠道共享导致的切换失效：旧实现把 `KEYWAY_ATTEMPT_BUDGET`
  （默认 3）截断作用在全部候选渠道的组合总和上，首渠道多条线路/多把密钥即可
  耗尽整个预算，后续渠道（含令牌限定的次优先级渠道）完全不参与尝试、503 直接
  透传（违反 FR-K5「组合尝试上限 3 次，仍失败 → 换渠道」与 A9）；现改为
  **单渠道组合数 ≤ budget，组合耗尽 → 换下一候选渠道，全部渠道耗尽才透传**，
  chat 管线（`relay.plan`）与 responses/passthrough 管线（逐渠道 `planFor`）
  行为对齐；`plan` 同时对 matched+defaults 双命中的同一渠道去重（第二轮重试
  必然同样失败）；新增端到端测试覆盖「渠道1 多线路全部失败仍切换渠道2」
  （failover_test.go，chat 与 responses 双管线）；
  前版 v1.37：与 PRD v1.5.39 对应；前端**中英文切换与亮暗色主题**——① 自建轻量
  i18n（`web/src/i18n/`，无第三方依赖）：LocaleProvider + `useI18n().t(key,
  params)`，扁平 key 字典按页面拆分（common/layout/login/register/keys/channels/
  models/templates/tokens/guide/logs/stats/admin，共 482 key）；zh 字典为类型源
  （`DictKey = keyof typeof zh`），en 字典以 `satisfies Record<DictKey, string>`
  编译期校验 key 完整性；Provider 同步 antd locale（zh_CN/en_US）、dayjs locale
  与 `<html lang>`，并经 `setApiTranslator` 向 `api/client.ts` 注入翻译函数
  （非组件层的「请求失败（status）」兜底文案本地化）；语言持久化 localStorage
  （kw-locale，默认中文）；Guide 代码示例保持原样不翻译（可直接复制使用）；
  ② 主题（`web/src/theme.tsx`）：ThemeProvider（light/dark）+ localStorage
  （kw-theme），`initTheme()` 在 React 渲染前同步 `<html data-theme>`（防暗色
  刷新闪一帧亮色），未设置时跟随 prefers-color-scheme；antd 走算法切换
  （darkAlgorithm + 暗色 token 映射：布局底 #0e1417、头/侧栏 #121a1f、主色
  提亮 #3f96b0、表头 #162027 等），自定义样式全量 CSS 变量化（styles.css
  `:root` 与 `:root[data-theme='dark']` 双套取值），页面内联硬编码色改用
  `var(--kw-*)`（代码块/浅色块/边框/主色等）；③ 控制台头部新增语言
  （TranslationOutlined，显示目标语言缩写）与主题（Sun/MoonOutlined）切换按钮；
  前版 v1.36：与 PRD v1.5.38 对应；前端**移动端适配**——Layout 用
  `Grid.useBreakpoint`（`screens.lg === false` 判定，首帧按桌面渲染防闪烁）
  在窄屏（<992px）切换为头部汉堡按钮 + Drawer 抽屉导航（width 280，菜单/品牌
  与侧栏复用同一 JSX）；各列表与分组 Table 统一加 `scroll={{ x: 'max-content' }}`
  （列不再挤压，窄屏横向滚动）；styles.css 移动端媒体查询（≤768px）扩充：
  Modal `max-width: calc(100vw - 16px)` + content 限高 `100dvh` 纵向滚动、
  Modal 内 Input/InputNumber/Select/Picker `max-width: 100%`、Space 自动换行、
  Popover 限幅视口内、表格单元格 8px 紧凑、汇总带大数字缩小；Stats 页
  按渠道/按模型两列 `Col` 补 `xs={24}` 窄屏堆叠；index.html viewport 补
  `viewport-fit=cover` 与 `theme-color`；
  前版 v1.35：与 PRD v1.5.37 对应；最近生效流量**线路列左移**（撤销 v1.34 的
  列序交换）——渠道列改定宽 130（auto 平分曾占约 1/3 表宽把线路列挤右），
  线路列加宽至 260；列序维持 时间 → 渠道 → 线路 → 模型 → 状态；
  前版 v1.34：与 PRD v1.5.36 对应；最近生效流量**列序调整**——「线路」列左移
  至「渠道」前，线路作为实际路由结果先于渠道名扫读；
  前版 v1.33：与 PRD v1.5.35 对应；线路 URL **分层短显**——新增 `LineUrl`
  组件（统计页最近生效流量 + 日志页线路列共用）：域名主体 + 路径弱色展示、
  悬停 Tooltip 显示完整地址（含 via），列定宽 + ellipsis 超长省略
  （`showTitle:false` 避免原生 title 与 Tooltip 双浮层）；
  前版 v1.32：与 PRD v1.5.34 对应；tokens 汇总**紧凑单位显示**——统计汇总条
  「tokens（入/出）」改用 `fmtTokens`（3 位有效数字 K/M/B 紧凑单位，先取整再
  定档：999,999 直接进位 1M），悬停 Tooltip 显示入/出千分位精确值；分组表
  维持 `fmtInt` 精确等宽数字，列内逐位可比口径不变；
  前版 v1.31：与 PRD v1.5.33 对应；最近生效流量**补充实际路由线路维度**——
  `stats.recent`（LatestUsage）新增 `lineUrl`/`via` 字段，去重查询口径不变
  （仍按渠道×模型取 MAX(id) 最新一条），线路随该行一并取
  `COALESCE(line_url,'')`/`COALESCE(via,'')`；统计页最近生效流量表新增「线路」
  列（line_url 主显 + via 弱色后缀，历史日志无线路数据回退 —）；
  前版 v1.30：与 PRD v1.5.32 对应；前端**数字/货币展示精细化**——自托管 Inter
  字体（`@fontsource/inter` 400–800 字重，修复 fontFamily 声明 Inter 但从未加载、
  `$`/`%`/数字实际渲染在系统中文字体上的问题）；新增 `Money` 组件统一货币展示
  （`$` 符号小一号弱色、统计带大数字模式弱化费用小数拖尾、`%` 后缀弱化），
  `format.ts` 拆出 `fmtCostParts`（sym/int/dec 三段）供分层渲染，`fmtCost` 移除；
  覆盖统计/日志/管理页费用、模型目录单价、价目表价格列；
  前版 v1.29：与 PRD v1.5.31 对应；管理员统计**补齐按用户维度**（FR-M3/US11/A14
  原有要求，实现缺失）——`QueryStats` 管理员模式（userID=nil）新增 `stats.byUser`
  分组：按用户聚合请求数/tokens/费用/错误，id→用户名（已删除回退 `#id`）；
  **零用量用户从 users 表补齐**（GROUP BY logs 不会为无日志用户产生行）；
  价目补算查询补选 user_id 列、补算费用合入用户分组；`/api/admin/stats/export`
  CSV 新增"用户"维度行；管理统计页升级为时间窗选择 + 汇总条 + 按用户表 +
  按模型表 + 导出 CSV 按钮；
  前版 v1.28：与 PRD v1.5.30 对应；飞书自动建号**用户名直接取飞书昵称**（保留
  中文，去空格截断 32 字符，重名加随机后缀，空昵称回退占位名）——旧逻辑仅保留
  ASCII 字符，中文昵称被清洗为空、回退 `feishu-user` 占位名；存量占位名账号在下次
  飞书登录时自愈为当前昵称（healFeishuUsername，被占用则不变）；
  前版 v1.27：最近生效流量**同渠道同模型去重**——按
  （channel_id, model）分组取 MAX(id)（每组最新一条成功日志），再取最近 5 个组合，
  连续使用同一渠道+模型不再占满列表；
  前版 v1.26：限定渠道支持全部关闭（tokens 新增 `restricted`
  列区分"不限"（0）与"限定"（1，空启用集合 = 全部临时停用、路由零候选），
  路由过滤语义改为"非 nil = 限定（空切片零候选）、nil = 不限"（RouteFilter），
  撤销"至少保留一个启用渠道"守卫——临时关闭与吊销语义不同；
  前版 v1.25：探测端点优先级与流式探测；v1.24：移除限定主开关（令牌始终按面板
  列表顺序路由，消除"不限按渠道优先级 / 限定按面板顺序"两套规则的歧义；存量
  "不限"令牌打开面板以全部渠道按优先级预览、首次调整即固化；拖拽引入
  **@dnd-kit/sortable**（首个前端交互类运行时依赖，按压 4px 进入拖拽、让位动画、
  触屏可用），替换原生 HTML5 DnD）；
  前版 v1.23：探测覆盖 /v1/responses 端点形态；
  前版 v1.22：限定渠道面板交互逻辑修正——胶囊入口固定宽度、至少保留一个启用渠道、
  主开关重开恢复上次启用集合（会话级记忆）、拖拽热区收敛到行首手柄；
  前版 v1.21：探测模型回退与错误摘要；v1.20：探测协议判定对齐真实转发、探测矩阵
  并发化；v1.19：限定渠道面板体验修正；v1.18：模型目录价目点选；v1.17：流式保活
  与止损、usage 兜底估算；v1.16：撤销目录价目导入与价格展示优化；
  v1.15：令牌渠道顺序与启用集合分离；v1.14：统计页名称化/补算/时间窗/最近流量；
  v1.13：限定渠道面板交互优化；
  历史变更见文档各节与 PRD 变更记录）
- 日期：2026-12-24
- 关联文档：docs/PRD.md
- 本文档解决：架构、技术选型、数据模型落地、核心机制设计、协议转换决策表（PRD 开放
  问题 Q4）、API 设计、部署、测试与实施计划

---

## 1. 总体架构

单进程单二进制，前端静态资源经 go:embed 内嵌，SQLite 落盘，无外部依赖。

```
                         ┌──────────────────────── keyway 进程 ────────────────────────┐
Agent ──HTTPS 443──▶ 反代 ─▶│ gin Router                                               │
(Claude Code/Cline)        │  ├─ /v1/*            relay 层（鉴权→路由→转换→转发→日志） │
                           │  ├─ /api/*           console 层（Web 会话鉴权）           │
                           │  ├─ /oauth/feishu/*  飞书回调                              │
                           │  └─ /healthz                                                     │
                           │                                                            │
                            │  核心服务：                                                  │
                             │  routing   路由/优选/失败切换（内存缓存 + 写失效）            │
                             │  breaker   渠道×模型熔断（失败计数/探测·手动恢复）          │
                             │  convert   OpenAI ↔ Anthropic 双向转换（含流式）             │
                            │  proxyman  出站代理池（按代理复用连接、字节统计）             │
                            │  probe     按需线路预热 + 测试按钮矩阵（无定时循环）           │
                            │  fxrate    USD→CNY 汇率定时同步（auto 模式生效）              │
                            │  usage     异步日志批写 + 费用快照 + 保留期清理               │
                            │  store     GORM + SQLite(WAL)                                │
                           └────────────────────────────────────────────────────────────┘
                                     │ 直连 / 个人代理 / 公共代理
                                     ▼
                          上游线路 1..n（openai 型 / anthropic 型）
```

关键取舍：

| 决策 | 选择 | 理由 |
|---|---|---|
| 语言 | Go 1.23+ | 单二进制、流式/并发模型成熟、CGO-free 交叉编译 |
| Web 框架 | gin | 生态熟、中间件模型清晰 |
| 存储 | SQLite（glebarez/sqlite，modernc 纯 Go 驱动）+ GORM | 无 CGO，docker 镜像可 distroless；WAL 满足写并发 |
| 前端 | Vite + React + TS + Ant Design 5 + @dnd-kit/sortable | 控制台型 UI 开发效率；排序拖拽（手柄热区、让位动画、触屏） |
| 会话 | DB-backed 不透明 token（HttpOnly Cookie） | 服务端可即时吊销（用户禁用即全端下线） |
| 密钥加密 | AES-256-GCM，主密钥来自环境变量 | PRD G4：防拖库 |
| 流式 | 自定义 handler + http.Flusher，不缓冲 | PRD FR-R4 |

## 2. 代码结构

```
keyway/
├── docs/                    # PRD.md / DESIGN.md
├── server/
│   ├── cmd/keyway/main.go
│   └── internal/
│       ├── config/          # 环境变量加载与默认值
│       ├── store/           # GORM 模型、迁移、仓储；tenant.go 租户隔离深接口
│       │                     #   （用户私有资源读写唯一入口，C1/v1.97）
│       ├── crypto/          # aesgcm、bcrypt、令牌生成
│       ├── auth/            # 会话、网关令牌查找、飞书 OAuth
│       ├── api/             # /api console 处理器（按资源分文件；用户资源经 store.Tenant）
│       ├── relay/           # /v1 入口：openai.go / anthropic.go / models.go
│       ├── convert/         # 转换器（见 §7）+ 金样本测试夹具
│       ├── oauthkey/        # OAuth 账号密钥深模块：Lifecycle 刷新骨架 + SessionStore
│       │                     #   会话表 + Provider 接口与 Registry（chatgpt/claude
│       │                     #   供应商注册分发，v1.6.0/B11+B12）
│       ├── routing/         # 渠道模型路由、attempt plan、失败切换、缓存失效
│       ├── breaker/         # 渠道×模型熔断器（失败计数/探测·手动恢复）
│       ├── probe/           # 按需线路预热 + 测试按钮矩阵（成功联动关闭熔断）
│       ├── proxyman/        # http.Client 池（按代理 URL）、流量计数
│       ├── fxrate/          # USD→CNY 汇率定时同步（多源回退）
│       ├── usage/           # 异步日志写、价目、聚合查询
│       └── webui/           # go:embed dist
├── web/                     # Vite React 前端源码（src/i18n 中英字典、src/theme.tsx 亮暗主题、
│                            #   src/currency.tsx 费用货币切换——USD/CNY 展示层折算，v1.5.79）
├── Dockerfile               # 三阶段：node 构建前端 → go 构建 → distroless
├── docker-compose.yml
└── README.md
```

## 3. 数据模型（最终 DDL）

```sql
CREATE TABLE users (
  id INTEGER PRIMARY KEY,
  username TEXT NOT NULL UNIQUE,
  password_hash TEXT,                      -- 飞书-only 用户为 NULL
  feishu_user_id TEXT UNIQUE,              -- 绑定后非 NULL
  role INTEGER NOT NULL DEFAULT 1,          -- 1 user / 100 admin
  status INTEGER NOT NULL DEFAULT 1,        -- 1 启用 / 2 禁用
  created_at INTEGER, last_login_at INTEGER
);

CREATE TABLE sessions (                    -- Web 会话（DB-backed，可即时吊销）
  token_hash TEXT PRIMARY KEY, user_id INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);

CREATE TABLE keys (                        -- 上游密钥池
  id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL,
  name TEXT NOT NULL, value_enc BLOB NOT NULL, note TEXT DEFAULT '',
  status INTEGER NOT NULL DEFAULT 1,       -- 1 启用 / 2 禁用
  kind TEXT NOT NULL DEFAULT 'api',        -- api | chatgpt（OAuth 账号，v1.5.81；
                                           --  chatgpt 时 value_enc = 加密 JSON：
                                           --  access_token/refresh_token/account_id/
                                           --  plan/expires_at）
  last_error TEXT, cooldown_until INTEGER DEFAULT 0,
  created_at INTEGER,
  UNIQUE(user_id, name)
);

CREATE TABLE channel_templates (
  id INTEGER PRIMARY KEY, name TEXT NOT NULL,
  type TEXT NOT NULL DEFAULT '',            -- 兼容保留；模板不再配置协议类型，新模板存空串
  base_urls_json TEXT NOT NULL,            -- 线路数组 ≤5
  line_strategy TEXT NOT NULL DEFAULT 'auto',
  models_json TEXT NOT NULL, model_mapping_json TEXT DEFAULT '{}',
  forward_mode TEXT NOT NULL DEFAULT 'passthrough', -- passthrough | convert
  priority_default INTEGER NOT NULL DEFAULT 0,
  allow_public_proxy_default INTEGER NOT NULL DEFAULT 0,
  note TEXT DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1,
  copy_count INTEGER NOT NULL DEFAULT 0, updated_at INTEGER
);

CREATE TABLE channels (
  id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL,
  copied_from_template_id INTEGER,          -- 仅来源标记，不参与路由
  name TEXT NOT NULL,
  type TEXT NOT NULL DEFAULT '',            -- 目标协议，仅 forward_mode=convert 时必填；透明转发存空串
  base_urls_json TEXT NOT NULL,             -- ≤5
  key_ids_json TEXT NOT NULL,               -- ≤5 有序
  key_strategy TEXT NOT NULL DEFAULT 'ordered',  -- ordered|round_robin
  line_strategy TEXT NOT NULL DEFAULT 'auto',
  proxy_url_enc BLOB,                      -- 个人代理（可空）
  allow_public_proxy INTEGER NOT NULL DEFAULT 0,
  proxy_policy TEXT NOT NULL DEFAULT 'auto', -- auto=直连优先 | proxy_first=代理优先直连兜底 | proxy_only=仅代理（v1.79）
  models_json TEXT NOT NULL, model_mapping_json TEXT DEFAULT '{}',
  forward_mode TEXT NOT NULL DEFAULT 'passthrough', -- passthrough | convert
  priority INTEGER NOT NULL DEFAULT 0,
  price_multiplier REAL NOT NULL DEFAULT 1,   -- usd 模式折扣倍率
  pricing_mode TEXT NOT NULL DEFAULT 'usd',   -- usd | cny_ratio
  cny_ratio REAL NOT NULL DEFAULT 0,          -- cny_ratio 模式：$1 官方用量实收 ¥X
  is_default INTEGER NOT NULL DEFAULT 0,
  enabled INTEGER NOT NULL DEFAULT 0,          -- 默认 0=草稿（不参与路由）；GORM default 标签
                                               -- 会把零值替换为 DefaultValueInterface，取 0 才能写入草稿
  last_ok_at INTEGER, last_error TEXT, created_at INTEGER
);
CREATE INDEX idx_channels_user ON channels(user_id, enabled);

CREATE TABLE catalog_models (              -- 全局模型目录（管理员预置；点选数据源，不参与路由）
  id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE, pricing_model TEXT NOT NULL DEFAULT '',
  note TEXT DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER, updated_at INTEGER
);

CREATE TABLE line_stats (                  -- 探测结果（渠道×线路×路径）
  channel_id INTEGER NOT NULL, line_url TEXT NOT NULL, via TEXT NOT NULL,
  -- via: direct | personal | proxy:{id}
  last_probe_at INTEGER, latency_ms INTEGER, ok INTEGER, last_error TEXT,
  PRIMARY KEY(channel_id, line_url, via)
);

CREATE TABLE breaker_states (              -- 渠道×模型熔断（v1.5.45；行存在 = 熔断中）
  channel_id INTEGER NOT NULL, model TEXT NOT NULL,  -- model = 入站请求模型名（路由键）
  fail_count INTEGER NOT NULL DEFAULT 0,   -- 连续失败次数（≥ 阈值才落行）
  opened_at INTEGER NOT NULL DEFAULT 0,    -- 首次熔断时间
  cooldown_until INTEGER NOT NULL DEFAULT 0, -- 半开试探到期时间；认领时顺延到下一退避档
  last_error TEXT DEFAULT '', updated_at INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(channel_id, model)
);

CREATE TABLE proxies (                      -- 管理员公共代理池
  id INTEGER PRIMARY KEY, name TEXT NOT NULL, url_enc BLOB NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1, note TEXT DEFAULT '', created_at INTEGER
);

CREATE TABLE proxy_usage (                  -- 公共代理按用户流量（仅统计）
  user_id INTEGER NOT NULL, proxy_id INTEGER NOT NULL, day TEXT NOT NULL,
  bytes INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(user_id, proxy_id, day)
);

CREATE TABLE tokens (                      -- 网关令牌
  id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL, name TEXT NOT NULL,
  key_enc BLOB NOT NULL,                   -- 全文加密（支持界面回看）
  key_prefix TEXT NOT NULL,                -- 展示与日志用
  key_hash TEXT NOT NULL UNIQUE,           -- sha256，认证 O(1) 查找
  channel_id INTEGER,                      -- 旧单渠道限定（兼容保留）
  channel_ids_json TEXT DEFAULT '',        -- 启用的限定渠道集合（≤20；限定时空集合 = 全部停用）
  channel_order_json TEXT DEFAULT '',      -- 面板配置顺序（含已关闭渠道，纯 UI，路由不读）
  restricted INTEGER NOT NULL DEFAULT 0,   -- 1 = 限定（按启用集合过滤，空 = 零候选）；0 = 不限
  model_scope TEXT,                        -- 模型前缀通配（可空）
  expires_at INTEGER, revoked INTEGER NOT NULL DEFAULT 0, created_at INTEGER
);

CREATE TABLE model_pricing (
  model TEXT PRIMARY KEY,
  input_per_m REAL NOT NULL,
  cached_input_per_m REAL,                -- 缓存读单价（NULL → 回退 input_per_m）
  cache_write_per_m REAL,                 -- 缓存写单价（NULL → 回退 input_per_m；
                                          --   Anthropic 实际 1.25×，价目中显式配置）
  output_per_m REAL NOT NULL,
  currency TEXT NOT NULL DEFAULT 'USD', updated_at INTEGER,
  source TEXT NOT NULL DEFAULT ''         -- 价格来源：LiteLLM/models.dev/manual/import（v1.5.68；'' 历史数据）
);

CREATE TABLE logs (
  id INTEGER PRIMARY KEY, created_at INTEGER NOT NULL,
  user_id INTEGER NOT NULL, token_id INTEGER, channel_id INTEGER,
  template_source_id INTEGER,             -- 复制来源模板（可空，仅统计）
  line_url TEXT, via TEXT, key_id INTEGER,
  protocol TEXT,                           -- openai|anthropic（入站）
  model TEXT, upstream_model TEXT, status_code INTEGER,
  ttft_ms INTEGER, total_ms INTEGER,
  prompt_tokens INTEGER, completion_tokens INTEGER,
  cached_tokens INTEGER,                   -- 缓存读 token（归一化）
  cache_write_tokens INTEGER,              -- 缓存写 token（归一化，anthropic 专有）
  reasoning_effort TEXT,                   -- 推理强度（v1.5.53）：openai 原值 /
                                            --   anthropic thinking:N；NULL = 未开启
  input_cost REAL, output_cost REAL,       -- 写入时快照；未定价为 NULL
  client_ip TEXT NOT NULL DEFAULT '',      -- 调用来源 IP（v1.5.94；老记录空串）
  user_agent TEXT NOT NULL DEFAULT '',     -- 入站 User-Agent（v1.5.94；≤512B 截断）
  error TEXT                               -- 截断 512B
);
CREATE INDEX idx_logs_time ON logs(created_at);
CREATE INDEX idx_logs_user ON logs(user_id, created_at);
CREATE INDEX idx_logs_channel ON logs(channel_id, created_at);
CREATE INDEX idx_logs_key ON logs(key_id, created_at);
CREATE INDEX idx_logs_token ON logs(token_id, created_at);

CREATE TABLE invite_codes (
  code TEXT PRIMARY KEY, created_by INTEGER, used_by INTEGER, used_at INTEGER
);

CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT);
```

迁移：启动时 GORM AutoMigrate + logs 复合索引补建；价目表**无种子数据**
（v1.5.62 移除内置种子——种子按冲突跳过每次启动重插，会让价目表删除的条目
重启后复活；价目由导入/手工录入填充，同步仅刷新目录关联条目，v1.5.65）。

## 4. 认证与安全设计

### 4.1 Web 会话

- 登录成功 → 生成 32B 随机 token，sha256 存 sessions 表，原文置 HttpOnly+Secure+
  SameSite=Strict Cookie，默认有效期 7 天
- 每请求查 sessions（带过期清理）；用户被禁用 → 删除其全部 sessions（下一个请求即 401）
- CSRF：SameSite=Strict + 自定义头 `X-Keyway-CSRF`（前端每次携带，服务端强校验）；
  JSON-only API 不接受表单编码

### 4.2 网关令牌（/v1 鉴权）

- 格式：`sk-keyway-` + 43 字符 base62（32B 随机）
- 认证：`Authorization: Bearer` 或 `x-api-key` 取原文 → sha256 → tokens.key_hash 唯一索引
  命中（内存缓存，LRU 1000，写失效）→ 校验 revoked/expires/用户 status/可选
  channel 与 model_scope
- 令牌吊销/用户禁用：缓存写失效，下一个请求生效（满足 FR-T4/A10）

### 4.3 加密方案

- 主密钥：环境变量 `KEYWAY_SECRET`（32B，base64/hex；缺失时启动报错并提示生成命令）
- 密文格式：`AES-256-GCM(key=HKDF(KEYWAY_SECRET, purpose), nonce=12B random)`
  ‖ `nonce` 前置存储；每次保存重新随机 nonce（同值多次加密密文不同）
- 覆盖对象：keys.value_enc、tokens.key_enc、channels.proxy_url_enc、proxies.url_enc
- 界面回看：网关令牌支持（用户自己的）；上游密钥与代理 URL 编辑时留空=不变、填新值=覆盖。
  令牌详情回看接口仅允许所属用户调用，要求当前会话、CSRF 和二次确认；管理员 API 永不返回
  明文。创建响应可展示一次完整密钥，之后按同一回看流程取值。
- 管理员界面永不返回任何 *_enc 解密结果（API 层无该字段输出路径）

## 5. 路由与转发引擎

### 5.1 路由解析（FR-R1 / FR-MD）

```
resolve(model, user, token) → []RouteCandidate
  1. 按 user_id + name 查启用模型
  2. 查绑定该模型的启用渠道，并过滤 channel.enabled=1 与 token.channel_ids
  3. 排序：token 限定（restricted=1，过滤集合非 nil；空集合 = 全部停用、零候选）→
     按令牌绑定顺序（令牌级优先级，令牌页拖拽控制）；否则按 channel.priority 降序，
     稳定顺序作为平局规则
     （注：绑定顺序取自 channel_ids_json；channel_order_json 仅是控制台展示顺序，
     含已关闭渠道，不参与路由）
  4. 每个候选携带 channel.type（仅 convert 使用）、channel_id、channel.forward_mode 和上游模型名
  5. 为空且存在 is_default 渠道 → [default_channel]（模型名透传）
  6. 仍为空 → 404（错误契约见 PRD 7.3）
```

实现：每用户渠道模型列表和渠道状态缓存于 `sync.Map[userID]→snapshot`，模型列表/渠道 CRUD
后使该用户快照失效（单实例内完成，保证 FR-R7 即时生效）。`GET /v1/models` 从同一快照去重
模型名，仅返回至少有一个启用渠道的模型。

路由流程（全链路，v1.5.45：含熔断过滤、半开试探、按需预热与失败分类；
`/v1/responses` 与 `/v1/completions·embeddings` 管线以渠道为外层循环逐渠道
`planFor`，熔断视图/认领/记录逻辑与下图一致）：

```mermaid
flowchart TD
    REQ["客户端请求（chat · messages · responses · completions）"] --> AUTH["令牌鉴权（Bearer / x-api-key）"]
    AUTH -->|"失败"| R401["401"]
    AUTH -->|"成功"| RES["解析 model → Resolve：启用渠道 ∩ 模型列表命中 ∩ 令牌限定"]

    RES -->|"零候选"| DEF{"配置默认渠道？"}
    DEF -->|"有"| DEFC["默认渠道承接（模型名透传）"]
    DEF -->|"无"| R404["404 model 未命中"]
    DEFC --> SORT
    RES -->|"有候选"| SORT["候选排序：令牌限定→绑定顺序；不限→priority 降序"]

    SORT --> BV["breakerView：一次索引查询候选在该 model 上的熔断行"]
    BV -->|"全部候选熔断"| BYP["旁路：视图置空，行为与无熔断一致（可用性优先）"]
    BV -->|"部分 / 无熔断"| FIL["过滤视图"]
    BYP --> PLAN["plan：对每个候选渠道生成尝试序列"]
    FIL --> PLAN

    subgraph PLAN_SG["plan：对每个候选渠道生成尝试序列"]
        direction TB
        B1{"熔断且冷却未到期？"} -->|"是"| B2["跳过整渠道（0 次上游请求，不占预算）"]
        B1 -->|"否"| B3["密钥排序：ordered / round_robin，冷却密钥排后"]
        B3 --> B4["MaybeWarmup：line_stats 缺失 / 过期 → 异步预热（不阻塞本请求，见 §6.1）"]
        B4 --> B5{"line_strategy"}
        B5 -->|"manual"| B6["固定首线路 × 首路径"]
        B5 -->|"auto"| B7["orderCombos：健康且新鲜→延迟升序；未知→录入序；不健康殿后"]
        B6 --> B8["组合 × 密钥展开"]
        B7 --> B8
        B8 --> B9["预算截断：单渠道 ≤ AttemptBudget（默认 3）"]
        B9 --> B10{"熔断且冷却已到期？（半开）"}
        B10 -->|"是"| B11["仅保留首个组合，标记 trial"]
        B10 -->|"否"| B12["完整组合序列"]
    end

    PLAN --> EMPTY{"计划为空且做过熔断过滤？"}
    EMPTY -->|"是"| REB["以空视图重建（兜底可用性）"]
    EMPTY -->|"否"| RUN["逐组合执行"]
    REB --> RUN

    subgraph RUN_SG["逐组合执行（首字节保护：已向客户端写出任何字节即停止切换；流式首帧窥探见 §5.6）"]
        direction TB
        C0{"trial（半开试探）？"} -->|"是"| C1{"ClaimHalfOpen 原子认领"}
        C1 -->|"他人已认领"| C2["跳过该渠道 → 判定候选是否耗尽"]
        C1 -->|"认领成功"| SEND
        C0 -->|"否"| SEND["转发：passthrough 透传 / convert 转换"]
        SEND --> OUT{"上游结果"}
        OUT -->|"2xx / 3xx 非流式"| OK["回写客户端 + 落日志 + RecordSuccess 关闭熔断（请求结束）"]
        OUT -->|"2xx 流式（窥探后提交）"| SOK["结局记账（§5.6）：正常 RecordSuccess / 流内错误与异常终止 RecordFailure（请求结束）"]
        OUT -->|"2xx 流式（窥探未提交）"| N3["首帧错误/超时/零数据终止 → 按上游失败换下一组合（未写出任何字节，无损切换）"]
        OUT -->|"404"| P404["计熔断失败 + 透传 404（请求结束，不切换）"]
        OUT -->|"其他 4xx"| P4XX["透传（请求结束，不计熔断——客户端侧问题）"]
        OUT -->|"网络错误 / HTML / 5xx"| N1["落失败日志 → 换下一组合"]
        OUT -->|"401 / 402 / 403 / 429"| N2["换密钥（429 按 Retry-After、402 按配额长冷却），密钥耗尽换组合"]
        N1 --> SEG{"本渠道组合耗尽？"}
        N2 --> SEG
        N3 --> SEG
        SEG -->|"否"| C0
        SEG -->|"是"| RF["RecordFailure ×1（渠道×模型连续失败 +1）→ 换下一候选渠道"]
        RF --> MORE{"候选耗尽？"}
        C2 --> MORE
        MORE -->|"否"| C0
        MORE -->|"是"| R502["透传最后一次上游错误（保留状态码与 body）"]
    end
```

渠道与模型是“一个渠道绑定多个模型”的关系；同一模型可以被多个渠道绑定：

```mermaid
graph LR
    C1[渠道 A\npriority 100\n启用] --> M1[模型 claude-sonnet]
    C1 --> M2[模型 gpt-4o]
    C1 --> M3[模型 deepseek-chat]

    C2[渠道 B\npriority 80\n启用] --> M1
    C2 --> M4[模型 claude-haiku]

    C3[渠道 C\npriority 120\n停用] --> M1
    C3 --> M2

    R[请求 model=claude-sonnet] --> M1
    M1 --> C3
    M1 --> C1
    M1 --> C2

    style C3 fill:#eee,stroke:#999,color:#777
```

请求 `claude-sonnet` 时，停用的渠道 C 会先被过滤；渠道 A 优先于渠道 B。渠道 A 在首字节
前失败，才切换到渠道 B。透明转发模式不会执行协议转换，只有渠道高级设置启用 `convert`
时才按渠道协议类型转换请求和响应。

### 5.2 尝试计划与失败切换（FR-K5 / FR-S3 / FR-R2）

对每个候选渠道生成有序组合序列 `(line, path, key)`：

1. 线路排序：line_stats 中 `ok=1` 且延迟最低者优先；探测数据过期（>3 周期）视为未知，
   按 base_urls 录入顺序；`line_strategy=manual` 时固定第一条线路且不做路径优选
2. 路径展开（按渠道 `proxy_policy`，v1.79）：
   - `auto`（默认）：直连 → 个人代理（如配）→ 启用的公共代理（如 allow_public_proxy=1，
     按代理池顺序，参与探测矩阵的 ≤4 条）——历史行为
   - `proxy_first`：个人代理 → 公共代理 → 直连（代理健康时流量走代理；健康组合仍按
     延迟优选，代理优先只在组合未知/失败排序时生效）
   - `proxy_only`：个人代理 → 公共代理（直连**不参与**；无任何代理时空集合，API 保存
     时已校验拒绝）。需要渠道流量**固定**走代理（如经美国出口解除上游地区封锁）时使用
   - 集合总上限仍为 4 条；relay 与 probe（预热/矩阵）共用同一展开（`proxyman.Paths`）
3. 密钥选择：ordered → 首个未冷却密钥；round_robin → 原子计数取模（跳过冷却者）
4. 错误分类驱动下一跳：
   - 连接失败 / TLS 错误 / 拨号超时 → **换路径/线路**（同 key）
   - 401 / 402 / 403 / 429 → **换密钥**（同线路）；429 时对该 key 设冷却 =
     `Retry-After` 头（缺省 `KEYWAY_KEY_COOLDOWN_DEFAULT=60s`）；402（计费限额
     耗尽——中转/聚合型网关的余额或团队消费上限，官方 API 配额耗尽走 429）设
     长冷却 = `KEYWAY_QUOTA_COOLDOWN_S`（默认 3600s，限额多为天/周级）
   - 5xx 及其他 4xx → 换下一组合（先线路后渠道）
5. 预算：**按渠道粒度**——单个渠道最多尝试 budget（`KEYWAY_ATTEMPT_BUDGET`，
   默认 3）个组合，组合耗尽 → 换下一候选渠道；全部渠道耗尽 → 透传最后一次
   上游错误（保留状态码与 body）。注意预算不是跨渠道共享的全局上限：首渠道的
   多线路/多密钥组合不得挤占后续渠道的尝试机会（FR-K5/A9，v1.38 修正）
6. **首字节保护**：一旦向客户端写出任何字节（含流式首包），不再做任何切换，错误透传
   （v1.5.54 修订：流式首包提交前先**窥探首帧**判定，见 §5.6——首帧错误/超时/
   零数据终止时尚未写出任何字节，不构成首字节，仍可无损切换；提交后流内错误
   仅记账不切换）
7. **熔断过滤（v1.5.45，§5.4）**：生成尝试计划前按 `breakerView` 过滤候选渠道——
   熔断且冷却未到期的渠道整渠道跳过（不占预算）；冷却到期（半开）的渠道只放行
   首个组合并在执行时原子认领；该模型全部候选渠道熔断时旁路（视图置空，与无
   熔断行为一致）；参与尝试的渠道同时触发按需线路预热（§6）

### 5.3 转发管线（v1.92 统一编排）

三条代理管线（核心管线 chat/anthropic/gemini、OpenAI Responses、completions/
embeddings/images 透传）共用同一套失败切换骨架 `runRelay`（`orchestrator.go`），
管线自身只保留协议差异（`relayPipe` adapter）：

- **核心管线**（`relay`）：入站协议转换（`buildUpstreamRequest`，含 anthropic
  `?beta=true` 查询透传与 X-Keyway-Dropped 丢弃标注）、gemini 4xx 回落非流式、
  流式方言按出站协议选择；
- **Responses**（`HandleOpenAIResponses`）：chatgpt 密钥出站规范化与端点差异
  （FR-K11）、请求体按渠道缓存复用；
- **透传管线**（`HandleOpenAIPassthrough`）：非流式原样透传，耗尽走固定文案
  （不透传上游错误体），其余失败切换/密钥冷却/熔断记账与核心管线同源。

```
入站请求
 ├ MaxBytesReader(50MB)
 ├ 解析 protocol（按路径）+ 提取 model
 ├ 令牌鉴权 → user → relayCall 快照（token/user/effort/来源 IP/UA）
 ├ resolve → 协议过滤（OAuth 密钥/端点兼容性）→ runRelay（统一编排）
 │   ├ 熔断视图与空计划旁路（FR-B3）→ attempt plan（§5.2）
 │   ├ 逐组合执行（半开认领 FR-B2）：
 │   │   ├ relayPipe.BuildRequest → 出站端点/请求体（模型映射/协议转换）
 │   │   ├ http.Client（按 path 从 proxyman 取，连接池复用）
 │   │   ├ 拨号/TLS 超时 10s（渠道可覆盖）；响应头超时默认 1800s 可配
 │   │   ├ 失败分类（failKind）→ 密钥冷却/渠道状态/熔断分段记账/逐次日志
 │   │   ├ 流式：首帧窥探（FR-SG2）后 SSE 逐块转换写出（http.Flusher）
 │   │   └ 非流式：读全 body 转换写出
 │   └ 耗尽：末次错误透传（来源标注 + Retry-After，FR-R10）或固定文案
 └ usage 抽取：openai 取最后 chunk usage / anthropic 取 message_delta.usage
   异步投递日志（见 §8）
```

### 5.4 渠道×模型熔断器（breaker，v1.5.45）

**动机**：失败切换按请求重放——首渠道挂掉后每个新请求先在它身上耗尽整组尝试再切
备用渠道，浪费上游请求，且流量在渠道间反复振荡、拆散上游侧 prompt 缓存（命中率
下降）。熔断器在「渠道 × 模型」维度记住失败，令切换**有粘性**：冷却期内流量稳定
停留在备用渠道，到期后以最小代价（单组合试探）验证恢复才切回。

**状态机**（`internal/breaker`，单实例内共享、并发安全；half-open 非持久态，
由 `cooldown_until ≤ now` 派生 + 认领实现）：

```mermaid
stateDiagram-v2
    direction LR
    closed : closed（无行，内存计数 0..N-1）
    open : open（有行，冷却 600s×2ⁿ 上限 3600s）
    halfOpen : half-open（冷却到期，认领制单组合试探）

    [*] --> closed
    closed --> closed : 任一成功（2xx/3xx）计数清零
    closed --> open : 连续 N 个请求耗尽该渠道×模型组合
    open --> halfOpen : cooldown_until 到期
    halfOpen --> closed : 试探成功（删行，流量切回）
    halfOpen --> open : 试探失败（仅 1 个组合），冷却翻倍
    open --> closed : 探测成功 / 手动恢复 / 旁路流量成功
```

> 计入失败的上游形态：网络错误、HTML 回退、5xx、密钥级错误（401/402/403/429，
> 含换 key 后仍耗尽）、404（模型或端点不存在）、**流内错误事件与流异常终止**
> （v1.5.54 §5.6：流式按结局记账，正常见到终止标记才 `RecordSuccess`——
> 否则 200+SSE 错误事件会清零熔断计数）；其余 4xx（400/413 等客户端侧问题）
> 不计。触发阈值的 N 与各冷却时长见 §12 环境变量。

**恢复时间线示例**（渠道 1 priority 100 故障，渠道 2 priority 50 健康）：

```mermaid
sequenceDiagram
    participant CLI as 客户端
    participant GW as 网关
    participant C1 as 渠道 1（熔断维度：渠道1×模型m）
    participant C2 as 渠道 2

    Note over C1: 上游故障开始
    CLI->>GW: 请求 #1（模型 m）
    GW->>C1: 组合尝试（≤3）
    C1--xGW: 失败
    GW->>C2: 失败切换
    C2-->>GW: 200
    GW-->>CLI: 200（C2 承接）
    Note over GW: 连续失败计数 1/3
    CLI->>GW: 请求 #2（C1 尝试耗尽 → C2）
    Note over GW: 计数 2/3
    CLI->>GW: 请求 #3（同上）
    Note over GW: 计数 3/3 → 熔断（open）<br/>冷却 600s 开始
    CLI->>GW: 请求 #4..N
    GW->>C2: 直接路由（C1 零命中、零延迟损耗）
    C2-->>GW: 200
    Note over C1: 上游恢复（冷却期内零请求打向 C1）
    Note over GW: 冷却到期 → half-open
    CLI->>GW: 下一个请求
    GW->>C1: 单组合试探（ClaimHalfOpen 认领）
    alt 试探成功
        C1-->>GW: 200
        Note over GW: 删行关闭熔断，流量切回 C1
        GW-->>CLI: 200（C1 承接）
    else 试探失败
        C1--xGW: 失败
        GW->>C2: 该请求继续由 C2 完成（客户端无感）
        Note over GW: 重新熔断，冷却翻倍 1200s
    end
```

- **存储**：`breaker_states` 只保存熔断中的行（无行 = 关闭），复合主键
  (channel_id, model)——model 为入站请求模型名（路由键）；低于阈值的连续失败
  计数只在引擎内存（mutex map），重启清零（代价：重启后最多多付 N-1 个请求的
  尝试成本）。已开闸行的退避进度以 DB fail_count 为准推进：`RecordFailure`
  取 max(行 fail_count+1, 本地计数)——重启后本地归零不降级进度、不缩短冷却；
  乐观锁（fail_count 不变才写）+ 冲突重试防并发丢失更新，首次落行以
  OnConflict DoNothing 创建（并发创建败者转更新路径），opened_at 只在首次写入
- **失败记录粒度**：一个请求把某渠道某模型的组合**全部尝试耗尽**才计一次失败
  （chat 管线按渠道分段、段落切换时统一落账；responses / completions-embeddings
  管线在渠道循环后落账并以 seen 集合防 matched+defaults 重复命中双计）；404 与
  透传型管线的密钥级错误 401/402/403/429（这些码在 chat/responses 管线会继续
  换 key、由段落耗尽统一记录）直接计失败——404 即"模型/端点不存在"
  （model_not_found 类**模型维度**故障，正是按模型熔断要捕获的形态）；
  其余 4xx（400/413 等客户端问题）不计
- **半开认领**（`ClaimHalfOpen`）：读行后以 `UPDATE breaker_states SET
  cooldown_until = :now + backoff(fail_count+1) WHERE channel_id = ? AND model = ?
  AND cooldown_until <= :now`，RowsAffected=1 即认领成功——原子性保证同一时刻仅一
  个试探在飞；顺延到**下一退避档**（与试探失败后 RecordFailure 写入的值一致），
  非计入型收尾（如 400 透传）不把冷却打回基础周期、退避进度得以保持，成功则整行
  删除；认领发生在试探**执行前**（chat 管线计划预生成、执行时认领），高优先级
  渠道持续成功时低优先级熔断渠道的试探窗口不会被无谓消耗。失败试探只花 1 个组合
  （不是整组预算），该请求自动切换到备用渠道完成，客户端无感
- **恢复信号**：① 半开试探成功（上条）；② 「测试渠道」探测成功——
  `probe.Result.Model` 记录判定健康的模型，矩阵返回后逐模型 `RecordSuccess`
  （矩阵覆盖模型列表前 3 个）；③ 前端手动恢复 `Reset(channelID, model)`
  （model 空 = 整渠道，删除行并清零计数，删除渠道与改配移除模型时联动清理——
  `PruneModels`，默认渠道承接任意模型故不清理）；④ 全候选旁路
  期间的真实流量成功（`recordUpstreamOutcome` 对 2xx/3xx 调 `RecordSuccess`）——
  旁路是唯一绕过冷却直接命中熔断渠道的流量路径
- **全候选熔断旁路**：`breakerView` 发现该模型全部候选渠道（matched+defaults，
  剔除协议不兼容的必然不尝试者）都熔断时返回空视图——旁路后行为与无熔断完全
  一致（可用性优先：此时无处可切），旁路尝试成功即自动关闭；chat 管线另有兜底：
  视图过滤后尝试计划为空（如其余渠道无密钥）时同样以空视图重建
- **默认参数**：阈值 3 / 冷却 600s / 退避上限 3600s（§12 环境变量可调）

### 5.6 流式失败检测与切换（streamguard，v1.5.54，FR-SG）

**动机**：中转/聚合型网关在流式请求下常以 **200 + SSE 错误事件**表达失败
（oct-yescode 实测：Codex Responses 协议 `type:"error"` /
`upstream_error stream_read_error`，配额耗尽亦然）。旧实现失败切换与熔断
全部挂在 HTTP 状态码上：200 → 直接记成功（`recordUpstreamOutcome` 会
`RecordSuccess` 清零熔断计数）并把错误帧透传给客户端——限额渠道既不切换
也永不熔断，客户端无辜中断。

**协议依赖面（刻意最小化）**：只依赖少量「锚点」，它们是客户端契约的一部分
（SDK/Agent 都靠它们判断响应结束），是协议中最稳定的面；其余事件种类与字段
的演进不影响检测：

| 锚点 | chat | responses | anthropic |
|---|---|---|---|
| 终止标记 | `data: [DONE]` | `response.completed/failed/incomplete/cancelled` | `message_stop` |
| 错误帧 | 顶层 `error` 对象 | `type=="error"`、`response.failed` 嵌套 | `type=="error"` |

传输层事实（EOF / 读错误 / 空闲超时 / 客户端断开）零协议依赖。记账宽松化
（lenient）：只在「明确看到错误帧」或「未见终止标记的异常终止」时计失败，
未知的新终止事件形态最多导致一次误记，连续失败阈值可吸收。

**组件**（`internal/relay/streamguard.go`）：

- `classifyDataLine(dialect, line)`：单行分类（frameData / frameTerminal /
  frameError），解析尽力而为，非法 JSON 按普通帧
- `streamTracker`：透传循环逐行喂入，结束时给结局（fateOK / fateErrFrame /
  fateAborted / fateClientGone）；错误事件晚于终止标记仍计失败（错误后置
  同样是流内失败）；`feedTail` 处理无换行残段
- `peekFirstData(resp, dialect, timeout, ctx)`：首帧窥探——首个**数据帧**
  为正常内容或终止标记才提交（非数据行如 SSE 注释/event 行不触发提交，
  继续等待）；错误帧 / 零数据 EOF / 首帧超时（复用
  `KEYWAY_IDLE_STREAM_TIMEOUT_S`，`time.AfterFunc` 关闭 body 解除阻塞读）/
  客户端断开 → 返回未提交 + 失败摘要，窥探缓冲字节带回供提交路径写出

**streamResponse 重构**：先窥探（阶段一，未提交）→ 提交响应头、窥探缓冲经
既有行循环写出（阶段二）→ 后续读取透传并由 tracker 追踪（阶段三）。跨协议
转换按**上游**方言判定（转换器入口侧），与透传一致；保活 ping/空闲超时/
客户端断开（`clientGone` 标志区分结局）行为不变，idle 超时起点含窥探阶段。

**管线接线**（chat 按 `a.protocol` 取 dialectChat/dialectAnthropic，responses
取 dialectResponses）：

- 未提交失败 → 等同网络错误：`MarkChannelStatus(false)`、逐次尝试落失败
  日志（状态码记 502 + 流内错误摘要，保持错误率统计口径）、`continue` 换
  下一组合；渠道段落耗尽由既有分段逻辑计熔断（FR-SG2）
- 提交后按结局记账（`recordStreamOutcome`，FR-SG1）：fateOK →
  `RecordSuccess`；fateErrFrame / fateAborted → `RecordFailure`（摘要入
  熔断行 last_error 与日志 Error 列）；fateClientGone 不计（不归上游）

### 5.5 出站代理管理（proxyman）

- `map[proxyURL]*http.Client`：http/https 用 `http.ProxyURL`；socks5 由 net/http
  原生支持（`socks5://` scheme 的 Transport.Proxy）
- 每客户端独立 Transport 与连接池（MaxIdleConnsPerHost=32，IdleConnTimeout=90s）
- 公共代理字节统计：包装 `http.ResponseWriter` 不适用（上游方向），改为在 Dial 处
  无法计数——**落点**：对经公共代理的响应 Body 包一层 `countingReader`，
  累计到内存 `map[(user,proxy,day)]bytes`，每 30s 批量 UPSERT proxy_usage（仅公共代理）
- 直连与个人代理不计流量（PRD 仅要求公共代理统计）

## 6. 探测器（probe，v1.5.45 起无定时循环）

两条路径，共用同一套最小流式请求构造（`probeOne`）：

### 6.1 按需线路预热（`MaybeWarmup`，FR-S1，取代定时探测）

- **触发**：relay 生成尝试计划时（`plan` 内），对参与尝试的渠道调用——
  line_stats 缺失或整体过期（> 3 个预热周期）时**异步**补一次线路质量探测，
  本请求按现有数据继续路由（不阻塞）；已有新鲜数据（如刚点过「测试」）则
  对齐到其过期时刻后跳过；前置校验（无模型列表/无线路）不消耗节流窗口，
  渠道配置补齐后下一个请求即可触发
- **节拍与开关**：`KEYWAY_PROBE_INTERVAL_MIN`（默认 30 分钟）为预热新鲜度
  周期；**0 = 关闭预热**（线路排序回退录入顺序）。next map（mutex）节流，
  并发请求不会重复触发；**有流量的渠道按流量节拍保鲜，无流量渠道零成本**——
  这是与定时循环的本质区别（定时循环对闲置渠道也持续付费）
- **探测内容**：每条线路×路径组合发**一个**最小请求——渠道首个模型、其首选
  端点形态；**宽松判定（loose）**：任意 <500 的非 HTML HTTP 响应都记线路通并取
  其延迟（4xx 是模型/密钥维度问题，不代表线路质量差——任何模型的响应延迟都
  代表线路质量）；网络错误、HTML 回退（SPA）、5xx 记为不通
- 结果 UPSERT line_stats（latency_ms / ok / last_probe_at）供 `orderCombos`
  路由排序，**不碰渠道级健康字段**（宽松判定下线路通 ≠ 渠道健康，渠道
  last_ok_at/last_error 仅由「测试渠道」的严格判定更新）；矩阵上限 = 5 线路 ×
  4 路径，超出截断（直连与个人代理优先保留）

预热决策与执行流程：

```mermaid
flowchart TD
    REQ["请求进入 plan（该渠道参与尝试）"] --> W0{"line_strategy = manual？"}
    W0 -->|"是"| NW1["不预热（固定首线路，无优选）"]
    W0 -->|"否"| W1{"预热已开启？<br/>（KEYWAY_PROBE_INTERVAL_MIN）"}
    W1 -->|"否（0 = 关闭预热）"| NW2["不预热<br/>线路排序回退录入顺序"]
    W1 -->|"是"| W2{"节流：next[渠道] ≤ now？"}
    W2 -->|"否"| SK["本次跳过（并发请求不重复触发）"]
    W2 -->|"是"| W3{"line_stats 新鲜？<br/>（最近探测 ≤ 3×周期）"}
    W3 -->|"是"| W4["next 对齐到数据过期时刻，返回"]
    W3 -->|"否 / 缺失"| W5["认领节流窗口 → 异步 warmup（本请求按现有数据继续路由）"]

    subgraph WARM_SG["warmup（后台 goroutine）"]
        direction TB
        A1["解析渠道：密钥 / 线路 / 路径（直连 + 个人 + 公共代理 opt-in）"]
        A2["每条 线路×路径 组合并发发 1 个最小流式请求<br/>渠道首个模型 × 其首选端点形态"]
        A3{"响应判定（宽松 loose）"}
        A3 -->|"2xx / 3xx / 4xx 且非 HTML"| A4["记线路通 + 延迟<br/>（4xx 是模型/密钥维度问题，不代表线路差）"]
        A3 -->|"网络错误 / HTML / 5xx"| A5["记线路不通"]
        A4 --> A6["UPSERT line_stats（不碰渠道级健康字段）"]
        A5 --> A6
        A1 --> A2 --> A3
    end
    W5 --> WARM_SG
    WARM_SG --> ORD["后续请求 orderCombos 排序：<br/>健康且新鲜→延迟升序；未知→录入序；不健康殿后"]
```

### 6.2 「测试渠道」/「逐密钥测试」按钮（诊断，用户主动触发）

- 全矩阵：线路（≤5）× 路径（≤4）= ≤20 组合，**组合间并发探测**（总耗时≈单组合），
  前端点击后立即打开结果弹窗进入探测中状态；管理员"立即探测"与用户按钮同源
- **模型回退**（v1.5.23）：取渠道模型列表前 3 个非空项依序回退（中转站常见
  "部分模型分组无渠道/provider 不命中"，固定首模型会把可用渠道整体误判为不健康），
  任一模型成功即组合健康，`Result.Model` 记录判定健康的模型
- 失败信息解析上游错误响应体 `error.message`（截断 120 rune），按
  "模型（/端点: 错误；…）；…"逐条汇报；单组合的模型 × 形态回退共享 `probeWait`
  （30s）总超时
- **成功联动关闭熔断**（FR-B4）：矩阵返回后对 OK 组合逐模型
  `breaker.RecordSuccess`——与真实转发完全一致的最小流式请求已走通，足以证明
  渠道×模型可用，点击「测试」即顺带恢复矩阵覆盖到的熔断模型
- 逐密钥测试（`ProbeKeys`）：首线路直连路径逐把密钥并发探测

### 6.3 最小流式请求构造（`probeOne`，预热与按钮共用）

- **端点形态与真实转发一致**（v1.5.22/24/25/27 修正）：请求模型名先经渠道
  model_mapping 映射（`routing.ApplyModelMapping`，relay 与 probe 共用）；
  三种形态：anthropic（`/v1/messages` + x-api-key）、openai-responses
  （`/v1/responses` + Bearer，Codex 主力端点）、openai（`/v1/chat/completions`
  + Bearer）；**responses/messages 优先、chat 靠后**（v1.5.27，agent 主力流量
  优先）：`claude*` → messages → responses → chat；其余 → responses → chat →
  messages；convert 在显式协议族内排序。passthrough 渠道 `type` 恒为空且不参与
  转发，探测不依赖它
- **流式化**（v1.5.26）：所有形态 `stream:true` + `Accept: text/event-stream`，
  读到响应头/首事件即判通并立即断开止损——非流式下 responses/messages 须等完整
  推理（慢思考模型首 token 10s+），流式化后耗时≈排队+鉴权（实测 0.6~8s）且不
  消耗输出 token；失败路径仍读完整错误体摘要
- 使用该渠道当前首选可用密钥（会消耗极少量上游额度，文档明示）
- 探测不产生 logs 记录（PRD FR-S6）

## 7. 协议转换（PRD 开放问题 Q4 决策表）

四个方向：`OI→AO`（openai 入→openai 出，透传）、`OI→AN`、`AI→AN`（透传）、`AI→OI`。
透传 = 仅改写鉴权头（+模型映射）后原样转发；转换 = 解析重建。

`forward_mode=passthrough` 是默认路径：网关保留入站协议和报文结构，仅替换线路、鉴权信息
和必要的模型映射。只有渠道高级设置选择 `convert` 时，才使用 `channels.type` 选择跨协议
转换器；`channels.type` 仅在该模式下必填（其余存储为空，对路由无影响）。模型列表属于渠道
基础配置，协议类型不出现在模型管理页和预制模板页。

Gemini 原生入站注册 `POST /v1{beta}/models/{model}:{action}`，允许 `generateContent`、
`streamGenerateContent`（SSE）和 `countTokens`。Gemini CLI 以 `x-goog-api-key` 传网关
令牌。relay 按 URL 模型名解析令牌范围与透明转发渠道，拼接线路前缀、入站版本、映射后的
模型和方法，替换鉴权头后直接发送请求体。重用线路与密钥轮换、熔断和代理流量统计。
流式检测以候选的 `finishReason` 或明确的 `promptFeedback.blockReason` 为结束信号，
识别顶层错误事件。日志从 `usageMetadata` 读取用量，思考令牌计入输出，用缓存命中量
区分输入计费档。透明转发渠道探测 `gemini-*` 模型时优先使用原生流式方法。

Antigravity CLI 会将 `: PING` 解析为非法数据块。Gemini 原生流在首帧窥探通过后，
对窥探缓冲、后续完整行及末尾残行统一过滤以 `:` 开头的注释和纯注释事件的空行。
数据行及其分隔符原样写出。上游字节计数与空闲计时在过滤前更新。

### 7.1 请求字段映射（OI→AN）

| OpenAI 入站 | Anthropic 出站 | 决策 |
|---|---|---|
| messages[].role=system（含 content parts） | 顶层 system（文本拼接） | ✅ 完整支持 |
| messages[].role=user/assistant 文本 | messages 同角色 text 块 | ✅ |
| content[].type=image_url（http(s) 或 data:base64） | image 块：url source / base64 source（media_type 从 data URI 解析） | ✅ |
| assistant.tool_calls[] | assistant content 的 tool_use 块（arguments JSON string→object） | ✅ |
| role=tool {tool_call_id, content} | user 消息内 tool_result 块 | ✅ |
| 连续同角色消息（openai 允许） | 合并为单条（anthropic 要求 user/assistant 交替） | ✅ 合并 |
| max_tokens / max_completion_tokens | max_tokens | 缺省填 `DEFAULT_MAX_TOKENS=8192`（anthropic 必填） |
| temperature / top_p | 同名 | ✅ |
| stop → stop_sequences | | ✅ |
| tools[].function{name,description,parameters} | tools[]{name,description,input_schema} | ✅ |
| tool_choice auto/none/required/{function} | {type: auto/none/any/tool,name} | ✅ |
| stream_options.include_usage | （anthropic 流式总是带 usage） | 忽略 |
| n>1 | — | ❌ 400 明确报错（单选一限制） |
| response_format（json_schema 等） | — | ❌ v1 丢弃并在响应头 `X-Keyway-Dropped` 标记 + debug 日志；结构化输出场景请用同协议渠道 |
| reasoning_effort / top_k / logit_bias / presence_penalty / frequency_penalty | — | ❌ 丢弃（X-Keyway-Dropped 列出） |
| user | metadata.user_id | ✅ |

### 7.2 请求字段映射（AI→OI，Claude Code → openai 型渠道）

| Anthropic 入站 | OpenAI 出站 | 决策 |
|---|---|---|
| system（string 或 blocks） | messages[0] system 文本 | ✅ |
| messages[].content 文本/图片块 | user content（图片→image_url） | ✅ |
| user 内 tool_result 块 | role=tool {tool_call_id} | ✅ |
| assistant 内 tool_use 块 | assistant.tool_calls[]（input→arguments JSON string） | ✅ |
| assistant 内 thinking 块 | — | ❌ **丢弃**（历史思考不回传上游；记 debug） |
| cache_control（任意字段上） | — | ❌ 剥离（记 debug，每请求一次） |
| max_tokens | max_tokens | ✅ |
| stop_sequences → stop；temperature/top_p 同名 | | ✅ |
| tools / tool_choice | 反向同 7.1 | ✅ |
| anthropic-version 等专有头 | 剥离 | ✅ |
| metadata.user_id → user | | ✅ |

### 7.3 响应与流式映射

**非流式 AN→OI**：content 文本块拼接为 message.content；tool_use → tool_calls[]
（input→arguments string）；thinking 块 → 非标准字段 `reasoning_content`（DeepSeek
惯例，下游 Agent 普遍识别）；stop_reason 映射 end_turn→stop、max_tokens→length、
tool_use→tool_calls；usage input/output→prompt/completion。

**非流式 OI→AN**：反向；上游若带 `reasoning_content`（DeepSeek reasoner 等）→ thinking 块。

**流式 AN→OI（SSE）**：

| Anthropic 事件 | OpenAI chunk |
|---|---|
| message_start | 首 chunk（role=assistant，usage.prompt_tokens） |
| content_block_start(text) | （无输出，等待 delta） |
| content_block_delta(text_delta) | choices[0].delta.content |
| content_block_start(tool_use) | delta.tool_calls[i]={id,type,function.name} |
| content_block_delta(input_json_delta) | delta.tool_calls[i].function.arguments 追加 |
| content_block_delta(thinking_delta) | delta.reasoning_content |
| message_delta(stop_reason, usage) | finish_reason 映射 + usage chunk |
| message_stop / ping | [DONE] / 忽略 |

**流式 OI→AN（SSE）**：反向合成 message_start / content_block_start / content_block_delta /
message_delta / message_stop 事件序列（含 event id 与递增序号，符合 anthropic wire 格式）；
`delta.reasoning_content` → thinking 块；`delta.tool_calls` 增量 → input_json_delta。

**usage 抽取**（透传/转换通用）：openai 流式取末尾 usage chunk（透传 openai 入站时
注入 `stream_options.include_usage`，避免依赖客户端默认携带；无则走本地兜底）；
anthropic 流式取 message_delta.usage。缓存字段（cached_tokens / cache_write_tokens）
按 §8.2.1 归一化。

**usage 兜底估算**（`relay/estimate.go`）：上游未回传 usage（对应字段为 0）时本地补齐，
**绝不覆盖真实值**——prompt 侧按入站请求文本估算（openai chat / anthropic messages，
口径与 count_tokens 一致：Σ ceil(runes/3.6)，含消息文本与工具定义）；completion 侧由
`streamTally` 累计流式增量文本（覆盖 OpenAI chunk delta、Anthropic content_block_delta、
Responses output_text.delta 三种形态）同口径估算。仅用于统计补齐，日志与账单标注口径
为上游返回优先。

**流式保活与止损**：OpenAI 和 Anthropic 入站每 15s 向客户端发送 SSE 注释行 `: ping\n\n` 保活，
防中间层（反代/CDN）空闲断连。上游持续无数据超过 `KEYWAY_IDLE_STREAM_TIMEOUT_S`
（默认 300s，0 关闭）时关闭上游连接止损。除 Gemini 原生入站外，关闭前发送注释
`: keyway: upstream idle timeout`。Gemini 长时间无数据时需留意反向代理的空闲超时设置。
客户端断开（request context 取消）立即关闭上游。写客户端经互斥锁串行化（读循环与
保活协程并发写），每次写出后立即 Flush；保活协程引用请求上下文的局部快照、并在读
循环结束后等待其退出（gin.Context 走对象池复用，防止跨请求残留访问）；空闲检测粒度
500ms（秒级超时配置不被 15s ping 周期拖慢）。**修订 v1.5.12"不做流式空闲超时"的决策**：
保活 ping 消除误杀场景（客户端侧不再因无字节而断），空闲超时仅在上游真正无输出时
触发并止损。

**count_tokens（AI 侧）**：本地估算 `Σ ceil(text_chars/3.6)`，响应格式符合 anthropic；
文档明示为近似值。

### 7.4 错误转换

- 同协议（OI→AO、AI→AN）：上游状态码 + body 原样透传
- 跨协议：状态码保留，body 转换为目标协议错误结构（openai `{error:{message,type,code}}`
  ↔ anthropic `{type:"error",error:{type,message}}`），message 保留上游原文

### 7.5 金样本测试（关键质量闸门）

`server/internal/convert/testdata/` 维护成对夹具：openai↔anthropic 的请求/响应/流式
SSE 序列（含工具调用多轮、图片、thinking、usage 各场景，来源为真实抓包脱敏）。
CI 强制双向 round-trip 一致后才允许合入。参考实现对齐 claude-code-router /
new-api 的已知语义（仅参考行为，代码自研）。

## 8. 用量、费用与统计

### 8.1 异步日志

- relay 完成（或失败）后组装 log 结构投递 `chan Log`（容量 4096）
- 单 goroutine 批写：满 200 条或 1s 刷盘；队列满则丢弃并计数告警（保护主路径，
  宁缺日志不断流）
- **逐次上游尝试各记一条**（v1.39）：失败切换的每个失败组合（渠道×线路×密钥）
  在发生时即落一条失败日志（status_code + 错误摘要，摘要复用探测的
  `UpstreamErrorSummary` 解析上游响应体 message，格式 `上游 %d：message`；
  网络错误与 HTML 回退记 502），最终成功的那次尝试另行一条；未发出上游请求的
  错误（请求体非法、无候选渠道）不落日志。统计口径 = 真实上游请求次数

### 8.2 费用快照（FR-L5，含缓存计价与渠道计价模式）

- 写日志时查 model_pricing（内存缓存，按库实例快照：价目+汇率+目录关联一次性载入；
  写路径——管理端 CRUD / 远程同步 / 汇率更新——显式失效，另设 60s TTL 兜底）。
  查价统一走唯一解析链 `usage.PriceCatalog.Lookup`（v1.95 起计费/公开汇总/目录
  展示三处共同消费，构建选项按消费方区分）：
  **目录关联价目 → `upstream_model`（映射后）→ 入站 model**——先按
  `alias[入站名]` 取关联名条目（关联名未定价才回退），目录关联缺失时上游名/
  入站名直查；计费与目录展示仅精确匹配，公开汇总对每个候选名依次尝试完整名、
  bare 裸名、同 bare 后缀（同 bare 冲突按完整名字典序取首项）
- 基础公式（token 归一化后，官方 USD 价）：
  ```
  base_input  = (prompt_tokens − cached_tokens − cache_write_tokens) ÷ 1M × input_per_m
              + cached_tokens      ÷ 1M × cached_input_per_m
              + cache_write_tokens ÷ 1M × cache_write_per_m
  base_output = completion_tokens ÷ 1M × output_per_m
  ```
- 渠道计价模式（v0.9）：
  - `pricing_mode = usd`（默认）：`cost = base × price_multiplier`（美元渠道折扣）
  - `pricing_mode = cny_ratio`：`cost = base × cny_ratio ÷ usd_cny_rate`
    （人民币渠道：$1 官方用量实收 ¥cny_ratio，如 micu 渠道 0.5 表示 $1 → ¥0.5；
    汇率 `settings.usd_cny_rate` 默认 7.2，支持 manual 固定值 / auto 定时同步，
    见 §8.5）
- 缓存档回退：`cached_input_per_m` 为 NULL → 取 `input_per_m`；`cache_write_per_m`
  为 NULL → 取 `input_per_m`（Anthropic 实际 1.25×，在价目中显式配置）
- 未命中价目 → 费用 NULL；**统计查询时对窗口内费用 NULL 的成功请求按当前价目补算**
  （计入汇总与分组费用；快照语义仅覆盖已定价行——价目补齐后历史未定价行不再长期显示
  "部分未定价"；补算的渠道计价参数取当前值，渠道已删除按 usd × 1 兜底），补算后仍未
  命中价目的行才计入"部分未定价"
- 耗时指标（v1.0）：`ttft_ms`（请求开始到首个写出块）、`total_ms` 随日志落库

### 8.2.1 usage 与缓存 token 归一化（转换/透传通用）

| 上游类型 | 字段 | 归一化 |
|---|---|---|
| openai 型 | usage.prompt_tokens | prompt_tokens（**已含**缓存部分） |
| openai 型 | usage.prompt_tokens_details.cached_tokens（DeepSeek 旧版：prompt_cache_hit_tokens） | cached_tokens |
| openai 型 | （无缓存写字段） | cache_write_tokens = 0 |
| anthropic 型 | usage.input_tokens | 与 cache_read/cache_creation **三段互斥**，归一化 prompt_tokens = 三段之和 |
| anthropic 型 | usage.cache_read_input_tokens | cached_tokens |
| anthropic 型 | usage.cache_creation_input_tokens | cache_write_tokens |

流式抽取位置不变（openai 末尾 usage chunk / anthropic message_delta.usage），同一
归一化函数 `normalizeUsage()` 处理（convert 包导出，relay 层与转换层共用，金样本覆盖）。

### 8.3 聚合查询

- 用户页/管理员页均直接 `GROUP BY` logs（30 天 × ≤百用户 ≈ 10^6 行，命中索引足够）
- **错误判定口径（v1.5.55）**：`status_code >= 400 OR error IS NOT NULL` 计错误
  ——流内失败（v1.5.54 起记 200 + error 摘要）不再被算进成功；链路状态的 ok 判定
  为 `status_code < 400 AND error IS NULL`；最近生效流量取成功行同口径（流内失败
  行不进最近流量，同组合回退最近真实成功行）；费用补算口径不变（token 实际
  已消耗）；CSV 导出复用 `QueryStats` 自动生效
- 维度：user / model / channel / key / 天；管理员追加全员与公共代理流量（proxy_usage）；
  channel / key / user 分组查询后把 id 维度映射为**名称**（渠道表/密钥表/用户表 id→name，
  查询一次载入；已删除的回退 `#id`）。**user 分组仅管理员模式（userID=nil）返回
  （`stats.byUser`，v1.29）**：按用户聚合请求数/tokens/费用/错误，并从 users 表
  **补齐零用量用户**（GROUP BY logs 不会为无日志用户产生行，未产生过请求的成员以
  0 值行可见，管理员能看到每个用户的使用情况）；价目补算费用同步合入用户分组
  （补算查询含 user_id 列）；用户视角不含该维度
- 时间窗：`start` / `end`（YYYY-MM-DD，end 含当天）自定义起止（`GET /api/stats` 与
  管理端同参），未传时回退 `days`（默认 7，向后兼容）
- 按令牌筛选（v1.5.44）：`QueryStats` 追加可选 `tokenID`，在基础条件（时间窗 +
  `whereUser`）上叠加 `token_id = ?`——汇总、byChannel/byModel/byKey/byUser 分组、
  未定价补算（复用 base 闭包）与最近生效流量（recent 子查询单独追加同一条件）全部
  限定到该令牌；`GET /api/stats`、`/api/stats/export`、`GET /api/admin/stats`、
  `/api/admin/stats/export` 均接受可选 `tokenId` 查询参数（管理页 UI 一期未提供入口）；
  用户视角 user_id 与 token_id 双条件叠加，传他人令牌 id 天然查不到数据；
  前端统计页时间窗旁提供令牌下拉（数据源本人令牌列表，含已吊销）；
  索引 `idx_logs_token(token_id, created_at)` 与 channel/key 同构
- 最近生效流量（`stats.recent`）：**同渠道同模型只占一行**——先按
  `GROUP BY channel_id, model` 对成功（status_code < 400 且 channel_id 非空）日志取
  `MAX(id)`（每组最新一条），再 `ORDER BY id DESC LIMIT 5` 取最近 5 个组合，回传
  渠道名/模型/时间/**实际路由线路**（line_url + via，随该组最新一条取值，历史
  日志为空串）；不受统计窗口限制，API 层按 channel_id 批量补渠道名
- 渠道×模型链路状态（`stats.links`，v1.44 / FR-B7）：按（channel_id, model）
  GROUP BY 聚合窗口内全部**上游尝试**（口径同上——逐次尝试各计一条，失败切换的
  中间尝试计入），输出 attempts / ok / errorRate / avg(total_ms) / MAX(created_at)，
  LIMIT 500 按尝试数降序；API 层补渠道名并叠加 `breaker_states` 熔断快照——熔断
  中的组合即使窗口内零尝试也**补零行展示**（熔断的本意就是无流量，可见性不依赖
  流量），渠道已删的行剔除；用户视角限定本人渠道（`GET /api/stats/links`，
  统计页「链路状态」），管理端全量并附渠道所有者（`GET /api/admin/stats/links`，
  行含 owner——多租户 BYOK 下全量明细仅管理员可见）；与统计页时间窗（start/end/
  days）同参联动。**展示为同模型对比视图（v1.45/46）**：`LinksTable` 按模型分组
  （每组一个横跨整行的分组头行：模型名 + 渠道数/尝试数/组内错误率；组内渠道按
  错误率→延迟排序、熔断沉底），质量分级**只看错误率**（优 <5%/良 <20%/差 ≥20%，
  样本 <5 次不评级——可靠性与速度分离），延迟列显示相对模型内最优的倍数，
  「最优」标记样本充足且组内第一的组合（纯前端计算，API 与数据口径不变）
- CSV：服务端流式生成 `text/csv` 下载
- 若 v1.1 出现慢查询 → 增加 daily rollup 表（计划内，不在 MVP）

### 8.4 模型目录与渠道模型列表维护

- 全局模型目录 `catalog_models`（管理员手动收录常用模型，用户只关心自己用到的模型，
  可通过 `pricing_model` 关联任意价目表模型，且**关联价目参与费用计算**——v1.5.63
  起 `pricingSnapshot` 按目录关联生成计价别名）：仅作为渠道/模板表单的
  点选数据源与用户模型页的目录视图，**不参与路由**；删除目录项不影响已引用它的渠道配置。
  管理页"新增模型"弹窗的模型名为**纯输入框**（v1.5.71：目录与价目是单一映射关系，
  点选交互只在「关联价目」字段表达——该下拉在价目表（`GET /api/admin/pricing`）
  中本地筛选（包含匹配，antd 虚拟滚动），候选项带来源标签与输入/输出价摘要，
  选中后表单下方预览四档价目关联；目录外名称可自由输入。
- 渠道表单的模型候选 = 目录（启用项）∪ 用户已有模型（各渠道 models_json 并集，去重），
  目录外名称仍可自由输入（自定义中转模型名）。
- 用户模型目录提供“选择渠道添加”操作，复用模型绑定原子更新接口批量补充用户勾选的渠道；
  不自动修改其他用户渠道，避免将不被某个渠道支持的模型纳入路由。
- 用户模型页「我的模型」= 各渠道 `models_json` 并集；重命名/删除走
  `PUT /api/models/bindings`，事务内同时更新所选渠道的 `models_json` 和
  `model_mapping_json`（重命名顺带迁移映射）。
- 不创建用户级模型实体；空绑定模型不会出现在路由与 `/v1/models` 中。渠道表单和模型管理页
  共享同一数据来源，避免两套配置产生分歧。
- **新模型通知（通用通知中心，FR-MC4）**：纯前端派生结构，不落库、无后端改动。
  `components/NotificationCenter.tsx`：① Provider 拉取 `/api/channels` + `/api/models/catalog`
  计算「可添加模型」（目录启用项 ∖ 本人渠道模型并集）生成通知，id 取排序后模型名集合
  （目录增删模型都会换 id → 红点重现）；② 已读状态按用户存 localStorage
  （`kw-notify-read-<uid>` 的 id 数组，加载时修剪已失效 id），打开铃铛面板即全部已读、
  红点消失；③ `NotificationBell` = Badge dot + Popover 面板（模型清单 + 时间 +
  「去添加」跳 `/models?tab=catalog`）；④ 模块级 `emitNotificationsRefresh` 事件供
  模型绑定保存后即时重算。后续新增通知类型在 buildNotifications 追加生成器即可。

### 8.5 汇率同步（fxrate，FR-M7）

- **模式**（`settings.usd_cny_rate_mode`）：`manual`（缺省，管理员固定值，兼容存量
  行为）/ `auto`（定时同步覆盖）。切换由 `PUT /api/admin/settings` 持久化；auto 模式下
  表单提交的汇率固定值被忽略（仅同步写入）。
- **数据源**（三源顺序回退，任一成功即止）：frankfurter.dev（ECB 数据）→
  jsdelivr CDN（@fawazahmed0/currency-api）→ open.er-api.com；拉取超时 15s、响应上限
  1MB；值域 0.5~20 之外视为源异常继续回退（与管理员手动设置的有效范围一致）。
  `KEYWAY_FX_SOURCE_URL` 非空时覆盖为单一源（无回退，自建镜像/测试用）。
- **定时循环**（`Engine.Start`，main 后台协程，与 probe 同 stop/done 模式）：启动 30s
  后首跑、此后每 24h 一次；仅 auto 模式写入，manual 模式跳过；失败保留现有值并打日志，
  下个周期自动重试。
- **手动同步**（`POST /api/admin/exchange-rate/sync`）：`apply=true` 拉取并立即写入
  （不区分模式，auto 模式「立即同步」按钮）；`apply=false` 仅预览返回
  （manual 模式「获取最新」填充表单，确认后随保存落库）。全部源失败返回 502。
- **费用人民币展示**（v1.5.79，仅展示层）：`GET /api/exchange-rate`（会话鉴权）回显
  `usage.CurrentUsdCnyRate`（与计费同源，缺省 7.2）+ mode/source/updatedAt；前端
  `currency.tsx` 货币上下文——选择记忆于 localStorage（`kw-currency`），汇率模块级
  缓存整个会话拉取一次（ConsoleLayout 挂 Provider 时触发，失败/未就绪回退 USD）；
  `Money` cost 口径按 `USD × 汇率` 折算显示 ¥，价目（price 口径）与导出 CSV 恒 USD。
  汇率随 24h 同步变化，历史区间折算统一用当前生效值（与 cny_ratio 渠道折算口径一致）。
  返回体含 `sourceUrl`（命中源请求地址）。
- **写入**：`usd_cny_rate` + 元数据四键（`usd_cny_rate_source` 来源 /
  `usd_cny_rate_source_url` 命中源请求地址，manual 为空 /
  `usd_cny_rate_updated_at` RFC3339），usage 层每次读库计算，同步后即时生效；
  写入经 mutex 串行化（手动同步与定时循环可能并发）。

### 8.6 官方价目远程同步与同步元信息（FR-M4.2）

- **同步**：models.dev（`api.json`）与 LiteLLM
  （`model_prices_and_context_window.json`）双源，归一化 USD/百万 token（含缓存读/写档；models.dev 的
  `cost.{input,output,cache_read,cache_write}` 直取免换算），合并去重
  （v1.5.69：models.dev 先到先得——官方文档口径优先，LiteLLM 补缺名/裸名）。
  语义（v1.5.70 修订）：**全量 upsert**——`upsertRemote` 事务内逐条处理：价目表缺失
  → Create（Currency=USD，source 记命中源，added 计数）；已存在且来源为远程
  （models.dev/LiteLLM）或被 `linkedPricingModels`（catalog_models.pricing_model
  去重集）引用 → Updates 四档单价与 source（refreshed 计数）；manual/import 且未
  关联 → 跳过（人工维护优先，不覆盖）。**同步永不删除**（删除永久生效）。
  手动 `POST /api/admin/pricing/sync_remote` 与
  定时 `StartSyncLoop`（`KEYWAY_PRICING_SYNC_HOURS`，0 关闭）共用 `SyncRemote`
  （mutex 串行化），单源失败降级为警告，双源失败报错。
- **同步元信息**：至少单源成功时把完成时间写入 `settings.pricing_synced_at`
  （RFC3339，markSynced upsert），双源失败不记录；`pricing.Sources()` 暴露双源
  名称 + 链接（LiteLLM / models.dev）。
- **展示**：`GET /api/admin/pricing` 在价目列表外一并返回 `syncedAt` 与 `sources`，
  管理页价目表头部展示"最近同步时间 + 同步源链接"；按模型名排序 + 按模型名搜索筛选
  （v1.5.71：移除目录置前排序与"目录"标签——目录与价目的单一映射关系在模型目录侧表达）。
  条目**来源标签**（v1.5.68）：`source` 列——手工/导入灰标、远程源（LiteLLM/models.dev）
  紫标、历史空串不显示；筛选栏来源 Select（全部/LiteLLM/models.dev/手工/导入）与
  模型名搜索叠加过滤；  `PUT /pricing/:model` 的来源由服务端裁定（仅接受 `import`，
  其余强制 `manual`）。模型目录同样标识来源：`catalogModelDTOWithPricing` DTO 增
  `source`（关联价目条目的来源），CatalogPrice「价格模型」行与目录表单
  「关联价目」点选候选/选中预览附来源标签（共用 `SourceTag` 组件）。
- **模型目录关联单价**：目录（用户页与管理员页）单价列直接展示完整四档价
  （"标签 + $ 数值"两行：输入/输出主行 + 缓存读/缓存写副行，缓存档未配置时直接显示
  回退生效数值），数据来自 `catalogModelDTOWithPricing` 按模型名精确匹配
   model_pricing（与费用计算同口径；pricing_model 为空时回退目录名称）。价格数字统一经 `Money` 组件分层渲染
  （`fmtPrice` 4 位有效数字去尾零，`$` 符号小一号弱色、数字主体突出）；
  价目表四档价格列右对齐 + 等宽数字；Inter 字体自托管（@fontsource），
  数字/货币字形不再回退系统中文字体。

## 9. 预制渠道复制（FR-X2/X3）

- 入口整合：**新建渠道弹窗内提供"从模板开始"选择器**（用户侧不再有独立模板页），
  前端选中后把模板配置（线路、模型、映射、线路策略、公共代理默认值、优先级默认值）
  预填进表单，密钥留空；用户可在同一表单继续修改任意字段后保存，一次流程完成
- `POST /api/channels` 增加可选 `from_template_id`：后端校验模板存在且启用（否则 404），
  创建成功后自增模板 copy_count、渠道记录 `copied_from_template_id` 来源标记；
  字段值以用户提交为准（后端不做预填）
- 渠道表 `enabled` 列默认值改为 0（草稿）：GORM 对带 default 标签的零值字段会用
  DefaultValueInterface 覆盖写入值，default:0 使草稿 enabled=0 可正常落库
- "源模板已更新"提示：渠道列表接口联查 `templates.updated_at > channel.created_at`
  的来源标记，前端展示徽标（无自动行为）
- 模板删除：无级联（channels.copied_from_template_id 保留为悬挂标记，提示自然消失）

## 10. 飞书 OAuth（FR-A5）

```
GET /api/auth/feishu/url
  → https://open.feishu.cn/open-apis/authen/v1/authorize?app_id&redirect_uri&state
GET /oauth/feishu/callback?code&state
  1. POST /open-apis/auth/v3/app_access_token/internal  (app_id, app_secret)
  2. POST /open-apis/authen/v2/oauth/token              (code → user_access_token)
  3. GET  /open-apis/authen/v1/user_info                 (→ open_id, name)
  4. users.feishu_user_id 命中 → 建会话；未命中且注册开放 → 自动建号绑定
     （用户名 = 飞书昵称，保留中文、截断 32 字符，重名加随机后缀，空昵称回退
     feishu-user）；否则拒绝并提示
```

- app_id/app_secret 存 settings（secret 加密存储），管理员配置页含回调地址展示
- state 用带签名的随机数防 CSRF（HMAC + 5 分钟有效期）
- 历史占位名自愈：已绑定用户登录时若用户名仍为 feishu-user（旧版中文昵称被清洗
  产生的占位名），且当前昵称可用，则原位更新为飞书昵称
- 飞书登录关闭：按钮隐藏，已绑定用户密码登录不受影响（无密码的飞书-only 用户由
  管理员重置密码）

### 10.5 ChatGPT 账号 OAuth（FR-K9~K12，v1.5.81）

原理：复用 Codex CLI 的公开 OAuth client（PKCE public client）走
"Sign in with ChatGPT"，取得 access/refresh token 后直接调用 ChatGPT 后端
Responses 端点，消耗 Plus 订阅额度（与 API 余额隔离）。**社区方案，违反 OpenAI
ToS，有封号风险**——登录向导明示，用户自担。

> v1.6.0 模块归属（B11+B12）：本节描述的令牌生命周期机制（待完成会话表、
> 刷新/退避/软过期/401 自愈）自 v1.6.0 起沉淀在共享深模块 `internal/oauthkey`
>（`Lifecycle` + `SessionStore[T]`，供应商差异经 `Refresher` 回调注入），
> `internal/chatgpt` / `internal/claude` 为 `oauthkey.Provider` 薄适配层，
> relay / probe / api 经 `oauthkey.Registry` 按 kind 统一分发（见 §10.6）。

```
POST /api/keys/chatgpt/login/start
  1. 生成 PKCE（code_verifier 32B 随机 → S256 challenge）+ state（32B 随机）
  2. 待完成会话入内存表（state → {verifier, userID, expiresAt}，TTL 10 分钟）
  3. 返回 authURL =
     https://auth.openai.com/oauth/authorize?response_type=code
       &client_id=app_EMoamEEZ73f0CkXaXp7hrann
       &redirect_uri=http://localhost:1455/auth/callback
       &scope=openid profile email offline_access
       &code_challenge=...&code_challenge_method=S256&state=...
用户浏览器登录 → 跳转 localhost:1455（无人监听，页面报错——预期行为），
用户复制地址栏完整 URL 粘贴回控制台：
POST /api/keys/chatgpt/login/complete {callbackUrl, name?}
  1. 从 callbackUrl 解析 code+state，校验 state 归属当前用户且未过期（一次性）
  2. POST https://auth.openai.com/oauth/token
     grant_type=authorization_code&code&redirect_uri&client_id&code_verifier
  3. 解 access_token JWT（payload 不验签——签名校验由 OpenAI 后端在调用时完成，
     网关仅提取展示用 claim）：
     claim["https://api.openai.com/auth"].chatgpt_account_id / chatgpt_plan_type
  4. 建 keys 行：kind='chatgpt'，value_enc=AES-GCM(PurposeKey, JSON
     {access_token, refresh_token, account_id, plan, expires_at})，
     名称缺省 chatgpt-<account_id 后 6 位>
```

- **令牌刷新（EnsureFresh）**：relay `sendUpstream` 对 kind=chatgpt 的密钥解出
  JSON，`expires_at - now < 5min` 时以 refresh_token 换新
  （grant_type=refresh_token，OpenAI 可能轮转 refresh_token，新对整体落库），
  按密钥 ID singleflight 防并发重复刷新。v1.5.82 加固：
  - **读库最新令牌**：刷新前重新读密钥行——调用方持有的行可能早于上一次刷新落库，
    用已被轮换的 refresh_token 刷新会触发服务端复用检测、整组令牌作废；库中令牌
    已新鲜则直接返回
  - **后台执行**：刷新在独立 goroutine 中以 30s 超时跑完并落库，调用方 ctx 只约束
    等待（请求取消不中断刷新，避免服务端已轮换而本地未落库）
  - **失败退避**：暂时性失败（网络/5xx）1 分钟、令牌端点 4xx（refresh_token 失效）
    1 小时；期内直接返回上次错误不发请求，并同步设密钥 `cooldown_until`（组合排序
    把它排到可用密钥后）；刷新成功只撤销自己设的冷却（更晚到期的 429/402 冷却保留）；
    手动刷新无视退避
  - **错误归属**：刷新失败包装为 `errKeyUnavailable`，管线换下一组合但不记渠道
    last_error（错误已记在密钥上）
  - **代理路径**：刷新走本组合的代理客户端；直连组合用管理器默认客户端（尊重
    HTTPS_PROXY）
  - **到期时间**：JWT `exp` 优先，其次 `expires_in`，兜底 1h（缺省到期=当前时刻会
    让此后每个请求都刷新）
- **软过期 + 401 自愈（部署实测补丁，2026-10-28）**：access_token 的实际寿命
  （约 8~10 小时，官方 CLI 靠 refresh_token 高频轮换）远短于 JWT `exp` 声明
  （约 10 天）——仅按 exp 惰性判断，令牌会被上游静默失效后持续 401（生产事故：
  渠道 34 连续 16 次 401 触发熔断）。双兜底：
  ① bundle 新增 `refreshed_at`（每次获取令牌的 unix 秒），`EnsureFresh` 在
  exp 判定外叠加软过期：获取时刻超过 `accessLifetime`（7h，保守值）即强制刷新；
  存量 bundle 无该字段时回退密钥 `created_at`；`doRefresh` 的"库中已新鲜则跳过"
  同步叠加软过期判定
  ② relay `sendUpstream` 收到上游 401（chatgpt 密钥）→ 丢弃旧响应、
  `ForceRefresh`（无视退避）取新令牌、原样重建请求重发一次——就地自愈账号异地
  重登等提前吊销场景；仍 401 原样返回交由管线按密钥级错误换下一组合。请求构造
  收敛为闭包 `buildReq(token)`，重试与首发共享同一组头逻辑
- **令牌防外泄（v1.5.82）**：`chatgpt.IsBackendURL`（https + 主机名精确匹配
  `chatgpt.com`）三处把关——渠道保存（含 chatgpt 密钥则全部线路必须是后端，且不得
  与常规密钥混绑：两类密钥端点与请求体互不兼容）、配置导入（同一校验，防经导入
  复用本地同名 chatgpt 密钥绕过）、出站 `sendUpstream` / 逐密钥测试（存量违规数据
  兜底拒发）
- **按密钥选形态**：responses 管线按 `a.key.Kind` 经 `oauthkey.Registry` 而非渠道
  决定端点拼接与请求体规范化（声明支持 /responses 的 OAuth 供应商走其
  `AdjustEndpoint`/`PrepareRequest`，v1.6.0）；chat/messages/completions 管线经
  `filterUnsupportedKeys(ProtoOpenAIPassthrough)` 剔除全部 OAuth 账号密钥只用常规
  密钥，剔除后未命中返回 404
- **转发注入（仅功能必需项）**：`Authorization: Bearer <有效 access_token>` +
  `chatgpt-account-id: <account_id>` + Codex 协议头 `OpenAI-Beta:
  responses=experimental`、`originator: codex_cli_rs`（**仅客户端缺省时补齐**，
  客户端已带则原样透传，`chatgpt.ApplyHeaders`）；请求体缺省 `store` 字段时补 `store:false`
  （ChatGPT 后端要求，Codex 客户端本就携带）；`input` 为字符串时转为标准
  message 数组（后端只收数组，官方 API 的字符串形状出站前展开）。**端点拼接
  用 `httpx.UpstreamEndpointBare` 纯追加**（/codex/responses）——通用拼接的
  /v1 强插会产出不存在的 /codex/v1/responses，被 Cloudflare managed challenge
  以 403 HTML 拦截（部署实测定性，页面 `_cf_chl_opt` 特征）。**其余请求头经
  copyForwardHeaders 原样透传，不做指纹伪装**（v1.5.80 教训：透传即真实客户端
  指纹，伪造反增维护负担）
- **探测适配**：MaybeWarmup 与 ProbeChannel 对含 chatgpt 密钥的渠道直接跳过
  （探测消耗订阅额度且后端无轻量健康端点）；ProbeKeys 对 chatgpt 密钥解析有效
  令牌后发单个最小流式请求验证（用户主动诊断，成本 ≈ 十几 token；只试 responses
  形态，请求体经 `chatgpt.PrepareRequest` 与真实转发同一规范化）
- **订阅额度 429**：chatgpt 密钥的 429 无 Retry-After 时解析错误体
  `error.type=usage_limit_reached` 的 `resets_in_seconds` / `resets_at` 设冷却，
  无重置时间按 KEYWAY_QUOTA_COOLDOWN_S 长冷却（60s 默认冷却会让耗尽的账号每分钟
  被白打一次）
- **边缘拦截页**：上游以 401/402/403/429 返回 text/html（Cloudflare managed
  challenge 等）视为线路问题换组合、记渠道 last_error，不记密钥错误（全部管线）
- **线路**：渠道 base_url 填 `https://chatgpt.com/backend-api/codex`（openai 型，
  /v1/responses 透传管线原样复用）；国内不可直连，走渠道现有代理机制
  （个人/公共代理均可——用户明确不限制流量形态；固定出口更稳，控制台提示）
- **安全**：令牌 JSON 复用 PurposeKey 加密；日志/DTO 任何位置不回显令牌；
  `PUT /keys/:id` 拒绝为 chatgpt 密钥改值（只能改名/备注/启停/删除/刷新）；
  令牌交换与刷新走 `http.DefaultTransport`（尊重 HTTPS_PROXY 环境变量，
  覆盖服务端到 auth.openai.com 不通的场景）
- **导出导入（v1.5.82）**：完整导出不输出 chatgpt 密钥的令牌；导入跳过 chatgpt
  条目（含 v1.5.81 导出的带令牌文件）并提示在目标实例重新登录——同一组令牌被两个
  实例轮流轮换 refresh_token，必有一方失效
- **登录会话**：单用户待完成会话上限 5 个（超出淘汰最早的）；显式命名撞名如实报错，
  自动命名撞名加随机后缀；邮箱取 access_token 的 email / profile claim，其次 id_token

- **ChatGPT 设备码登录（v1.5.87，默认推荐）**：
  - `POST /api/chatgpt/login/device/start`（可选 `{proxyId?, proxyUrl?}`）：服务端调用
    `POST https://auth.openai.com/api/accounts/deviceauth/usercode`，返回 `sessionId`、
    `userCode`、`verificationUrl`（`https://auth.openai.com/codex/device`）、`interval` 与过期时间；
  - `POST /api/chatgpt/login/device/poll`（`{sessionId, name?, proxyId?, proxyUrl?}`）：服务端按
    `interval` 节流轮询 `POST https://auth.openai.com/api/accounts/deviceauth/token`（403/404 为
    pending、429 调大间隔、200 拿 `authorization_code` + `code_verifier` 后换取 `/oauth/token`
    并落库 `kind=chatgpt`）；原 PKCE 回调模式保留作备用，均支持代理出口选择。
- **Claude 账号 OAuth 登录（v1.5.87，`internal/claude`）**：
  - `POST /api/claude/login/start`：生成 PKCE 授权链接
    `https://claude.com/cai/oauth/authorize?code=true&client_id=9d1c250a-e61b-44d9-88ed-5944d1962f5e&redirect_uri=https://platform.claude.com/oauth/code/callback&...`；
    用户在官方回调页直接复制页面展示的 `code#state`（无需本地端口）；
  - `POST /api/claude/login/complete`（`{authCode, name?, proxyId?, proxyUrl?}`）：兼容
    `code#state`、完整回调 URL 或单会话纯 `code`，调用 `POST https://platform.claude.com/v1/oauth/token`
    换取令牌，尽力拉取 `GET https://api.anthropic.com/api/oauth/profile` 补齐邮箱与订阅类型，
    加密落库 `kind=claude`；
  - 出站仅允许 `claude.IsBackendURL`（`https://api.anthropic.com`），渠道禁混绑；转发至
    Anthropic 协议出站时由 `claude.ApplyHeaders` 删除 `x-api-key`、注入 `Authorization: Bearer`
    并合并 `anthropic-beta: oauth-2025-04-20`；自动刷新与 401 自愈同 ChatGPT 策略；跳过预热与矩阵探测，
    导出导入不迁移令牌。
- **安全与隐私加固（v1.5.87）**：
  - `relay.copyForwardHeaders` 剥离 `X-Forwarded-*`、`X-Real-IP`、`Forwarded`、`CF-*`、
    `True-Client-IP`、`Via`、`Cookie`、`Origin`、`Referer`、`X-Keyway-CSRF`、`Sec-Fetch-*`、
    `Sec-Ch-*` 及全部 RFC 7230 hop-by-hop 头，防止向 OpenAI/Anthropic 等上游透传用户真实 IP
    或泄露 `keyway_session` Cookie；
  - `httpx.safeCheckRedirect` 在跨域或协议变化时剥离 `Authorization`、`x-api-key`、
    `x-goog-api-key`、`chatgpt-account-id`、`Cookie`、`Proxy-Authorization`；
  - `doRefresh` 刷新成功后重置 `RefreshedAt`（修复 7h 后每次请求重复刷新 Bug）；`ForceRefresh` 与
    `EnsureFresh` 遵守死令牌退避（仅控制台手动刷新无视退避，且手动刷新自动复用绑定渠道的首选代理）；
  - `probe.ProbeKeys` 改由 `pm.Paths` 取渠道首选路径，严格遵循 `proxy_only` 策略。

### 10.6 OAuth 账号密钥深模块与 Provider 注册表（B11+B12，v1.6.0）

`internal/oauthkey` 为全部 OAuth 账号密钥（chatgpt / claude / 未来供应商）的
统一抽象层，两个子问题一并解决：

**① 生命周期深模块（消除 chatgpt / claude 双份重复实现）**

| 组件 | 职责 |
|---|---|
| `Bundle` | keys.value_enc 统一明文结构（access/refresh/account/org/plan/email/scope/expires_at/refreshed_at，两家字段超集；存量数据解密兼容） |
| `Lifecycle` | 刷新主流程骨架：解密读库最新令牌 →（临期 exp / 软过期 7h 判定）→ singleflight 刷新（同密钥并发共享一次网络请求，后台 goroutine 30s 超时跑完落库）→ 失败退避（5xx 1min / 4xx 死令牌 1h）与密钥 `cooldown_until` 联动 → last_error 维护；`EnsureFresh` / `ForceRefresh`（401 自愈，尊重退避）/ `RefreshNow`（控制台手动，无视退避）三个入口 |
| `Refresher` | 供应商差异回调接口：`RefreshToken(ctx, client, bundle)` 就地刷新（chatgpt 走 form 编码端点 + JWT claims 补齐；claude 走 JSON 端点 + scope/account 补齐） |
| `SessionStore[T]` | 泛型待完成登录会话存储：TTL 过期清理、单用户/全局上限淘汰（先淘汰再插入，恰压上限）、`Peek`/`Remove`/`MatchUnique`（纯 code 单会话匹配）/`Mutate`/`UpdateIf`（设备码轮询节流原子判定）原语 |

**② Provider 接口与 Registry（消除跨包按 kind 分支泄漏）**

`Provider` 接口覆盖跨包共享的窄能力面：`Kind` / `DisplayName` / `IsBackendURL` /
`BackendHint` / `ErrNotBackendURL`（防外泄三处把关）/ `SupportsProtocol`（协议
兼容性声明，替代散落的 `withoutChatGPTKeys` / `withoutClaudeKeys` 硬编码）/
`ProbeShapes`（探测形态）/ `EnsureFresh` / `ForceRefresh` / `RefreshNowWithClient`
（返回统一 `Credential{AccessToken, AccountID}`）/ `ApplyHeaders` /
`PrepareRequest` / `AdjustEndpoint` / `UsageLimitReset` / `InspectMeta`。
登录流程（授权链接 / 设备码轮询等供应商特异交互）**不在接口内**——api 保留两个
具体登录流 HTTP 路由入口直接对接各 Manager。

消费方与协议标记：

| 消费方 | 经 Registry 的路径 | 协议标记 |
|---|---|---|
| relay | 候选过滤 `filterUnsupportedKeys` / `filterForRelay`（核心管线出站协议 = 入站或 convert 渠道 type）、`sendUpstream` 凭据与鉴权头、401 自愈、429 冷却 `UsageLimitReset`、responses 管线端点与请求体规范化 | `ProtoOpenAIPassthrough` / `ProtoOpenAIResponses` / `openai` / `anthropic` / `gemini` |
| probe | `hasOAuthKey`（预热/矩阵跳过）、`keyPlainFor` 令牌解析、`ProbeShapes`、出站头与端点拼接 | 同上 |
| api | `keyDTO` 展示元信息、手动刷新、渠道绑定校验（`IsBackendURL` + 混绑禁止）、导出导入令牌不迁移、改值禁止 | — |
| cmd/keyway | 启动装配 `oauthkey.NewRegistry(chatgptMgr, claudeMgr)` 注入三处 | — |

新增第三个 OAuth 账号密钥供应商：实现 `Provider`（组合 `Lifecycle` 与
`SessionStore` 沉淀通用机制）→ 启动处 `Register` 一行 → relay / probe / api 的
分发逻辑零改动（`store.IsOAuthKey` 仅余数据导入 kind 白名单处使用）。

## 11. API 设计

### 11.1 控制台 `/api`（会话鉴权 + CSRF 头）

| 方法与路径 | 说明 |
|---|---|
| POST /api/auth/register /login /logout | 注册 / 登录 / 退出 |
| GET /api/auth/me；PUT /api/auth/password | 当前用户 / 改密 |
| GET /api/auth/feishu/url；PUT /api/auth/feishu/bind | 登录跳转 / 绑定解绑 |
| GET/POST/PUT/DELETE /api/keys[/:id] | 密钥池 CRUD |
| PUT /api/keys/:id/status | 密钥启用/停用（停用后不参与渠道轮换） |
| PUT /api/keys/:id/refresh | 手动刷新 ChatGPT / Claude OAuth 密钥令牌（支持可选代理参数；缺省自动复用渠道首选代理） |
| GET /api/proxies | 用户只读公共代理摘要列表（仅 id/name/note，供 OAuth 登录选择出口，v1.5.87） |
| POST /api/chatgpt/login/device/start；POST /api/chatgpt/login/device/poll | ChatGPT 设备码登录（默认推荐，支持代理出口与服务端轮询节流，v1.5.87） |
| POST /api/chatgpt/login/start；POST /api/chatgpt/login/complete | ChatGPT PKCE 回调链接登录（备用，支持代理出口，v1.5.81/87） |
| POST /api/claude/login/start；POST /api/claude/login/complete | Claude 官方远程授权码登录（PKCE + `code#state`，支持代理出口，v1.5.87） |
| GET/PUT /api/privacy/policy | 读取/保存当前用户的三层隐私保护策略（L1 基础 / L2 增强 / L3 内容，v1.5.88） |
| POST /api/privacy/test | 「试一试」实时脱敏与还原预览（不写内存 Vault、不记观测日志，v1.5.88） |
| GET/DELETE /api/privacy/events；POST /api/privacy/vault/clear | 查询/清空隐私保护观测摘要（不含原值明文）；清空用户内存映射表（v1.5.88） |
| GET/POST/PUT/DELETE /api/channels[/:id] | 渠道 CRUD（POST 支持可选 from_template_id：校验模板并计数，见 §9）。创建/编辑/导入三入口的写校验与字段应用统一走 `channel_write.go` 深模块（v1.96，C3）：6 步序列（基础字段 → 个人代理 → 仅代理策略 → 密钥归属 → 密钥绑定 → 字段规范化与加密应用）单点维护，`hasPersonalProxy` 等入口差异按 `channelWriteMode` 集中判定 |
| GET /api/channels | 读取渠道及其模型列表（模型管理页数据源） |
| GET /api/models/catalog | 全局模型目录（启用项，用户点选数据源，只读） |
| PUT /api/models/bindings | 原子批量加入、移出或重命名渠道模型 |
| POST /api/channels/:id/test；POST /api/channels/:id/test_keys | 矩阵测试 / 逐密钥测试 |
| GET /api/breakers | 本人渠道的渠道×模型熔断明细（模型/失败次数/熔断时间/最近错误；无行 = 关闭，v1.5.45） |
| POST /api/breakers/reset | 手动恢复熔断 `{channelId, model?}`（model 空 = 整渠道；校验渠道归属，下一个请求生效） |
| GET /api/templates | 模板列表（用户侧，含复制数） |
| GET/POST/PUT/DELETE /api/tokens[/:id] | 令牌 CRUD（列表仅返回前缀；DELETE 为删除记录） |
| PUT /api/tokens/:id | 更新令牌（名称 / 限定渠道；`channelIds` 启用集合（顺序即路由优先级）、`channelOrder` 面板顺序（含已关闭渠道，纯 UI）、`restricted` 限定标志三者分离——限定 + 空启用集合 = 全部临时停用（路由零候选），开关渠道不改变顺序） |
| POST /api/tokens/:id/reveal | 所属用户回看完整令牌（复制密钥按钮数据源） |
| POST /api/tokens/:id/revoke | 吊销令牌（立即失效，保留记录） |
| GET /api/logs | 自己的日志（分页/过滤；`failed=1` 仅看失败——error 非空跨状态码，含流内失败行，v1.5.56；`clientIp` 来源 IP 精确筛选，DTO 含 `clientIp`/`userAgent`，v1.5.94） |
| GET /api/stats | 自己的统计（含最近生效流量 recent：同渠道同模型去重后的最新 5 个组合，含实际线路 lineUrl/via；start/end 自定义时间窗，缺省 days） |
| GET /api/stats/links | 本人渠道的渠道×模型链路状态（尝试口径聚合 + 熔断快照叠加，熔断中零尝试也展示；v1.44） |
| GET /api/exchange-rate | 当前生效 USD→CNY 汇率与元信息（rate/mode/source/updatedAt，与计费同源；费用估算人民币折算展示用，v1.5.79） |
| GET /api/config/export?secrets=1 | 导出本人用户配置（密钥池/渠道/令牌）为 JSON 附件：secrets=1 完整备份（含密钥值/令牌明文/代理明文），缺省纯结构；已吊销令牌不导出（v1.5.50，见 §11.3） |
| POST /api/config/import | 合并导入用户配置文件（同名密钥复用、渠道/令牌新建加后缀、令牌按明文重建；单事务，返回计数与 warnings；4MB 上限） |
| 管理员（AdminAuth）：/api/admin/users、/api/admin/settings、/api/admin/models
  （模型目录 CRUD）、/api/admin/templates、
  /api/admin/proxies、/api/admin/pricing(+import、+sync_remote 远程同步)、
  /api/admin/stats、/api/admin/stats/links（全量渠道×模型链路状态，行含所有者）、/api/admin/invites、
  POST /api/admin/exchange-rate/sync（汇率手动同步，apply 写入/预览） | 见 PRD §5.9 |

### 11.2 中转 `/v1`（令牌鉴权）

按 PRD §7.1：`/v1/chat/completions`、`/v1/completions`、`/v1/embeddings`、
`/v1/images/generations`、`/responses`
（Responses API 透传）、`/v1/models`（OpenAI+Anthropic 双格式）、`/v1/messages`、
`/v1/messages/count_tokens`。
全部端点在根路径注册等价别名（`registerRelay` 同时挂 `/v1` 组与根组），客户端 base_url
带不带 `/v1` 均可；静态资源经 `r.NoRoute` 兜底，与根路径别名无冲突——NoRoute 仅对
GET/HEAD 生效（前端路由），非 GET/HEAD（如 POST 未注册路径）返回 404 JSON，
避免客户端把 index.html 当协议响应解析（Codex 直连 `/responses` 未注册时曾因此
表现为"无响应"且无限重试）。

**上游端点拼接**（`httpx.UpstreamEndpoint`，relay 与 probe 共用）：标准兼容站的对话
端点位于 `/v1` 之下，网关在 base_url 后统一拼 `/v1/{path}`；base_url 已以 `/v1`
结尾时直接拼 `{path}` 避免 `/v1/v1`。转发与探测同规则；**上游 2xx 却返回
text/html**（网关型站点对未知路径的 SPA 回退）视为该线路无此端点，转发时换下一
组合、探测时记为不健康，不作为成功透传给客户端。

`/responses`（`HandleOpenAIResponses`）为纯透传端点：请求体嗅探 model/stream →
路由解析（跳过 convert→anthropic 渠道）→ 模型映射后透传到上游 `/v1/responses`，
流式逐块回写；失败切换与 chat 管线同策略（网络错误/5xx/HTML 回退换组合、
401/402/403/429 换 key 并冷却）；usage 从 `response.completed` 事件的
`response.usage`（input/output_tokens 命名）嗅探归一化，协议转换的 Responses
版本留待 v2。

### 11.3 用户配置导出/导入（backup.go，v1.5.50）

**导出**（`handleConfigExport`）一次读出本人全部 keys / channels / 非吊销 tokens，
组装 `configExportFile`（version=1）后以 JSON 附件返回。跨实例可移植的关键是
**引用键选择**：渠道的密钥绑定导出为 `keyNames`（密钥名每用户内唯一），令牌的
渠道绑定保留原 DB id（文件内引用键）——导入侧统一重映射，ID 不跨实例生效。
`secrets=1` 时逐条 `crypto.Decrypt` 解出密钥值（PurposeKey）、令牌明文
（PurposeToken）与个人代理（PurposeProxy）；缺省为纯结构（不含任何明文）。
`mode` 字段仅作信息标注，导入按字段存在性自适应，同一文件允许混合。

**导入**（`handleConfigImport`）为合并语义（**重复导入幂等，不产生副本**），
整个流程在**单事务**内执行（硬错误整体回滚），条目级问题跳过并累计进
`result.warnings`：

| 对象 | 语义 |
|---|---|
| 密钥 | 同名复用现有（**不覆盖值**，绑定重映射到现有 id）；含明文且无同名 → 加密新建；无明文且无同名 → 悬空（KeysMissing，渠道绑定丢弃） |
| 渠道 | **同名跳过复用**（不新建副本，`channelIDByOld` 映射到现有渠道 id，令牌绑定据此落位）；无同名 → 新建：keyNames → keyIDs 重映射（去重、≤5），全部悬空 → 强制草稿（enabled=0，ChannelsDrafted）；写校验与字段应用统一走 `channelWrite.go` 深模块（`channelWriteImport` 模式，与手工创建/编辑同序列，密钥归属按名称重映射天然成立、类型注入事务内映射，v1.96）；is_default 落库后清其他默认 |
| 令牌 | **同名跳过**（不新建、不覆盖）；无同名 → 创建：含明文 → 校验 `sk-keyway-` 前缀后按明文重建（KeyEnc 重加密 + KeyPrefix + KeyHash），`key_hash` 全局唯一：文件内重复或库中已存在（他人持有同值令牌）跳过；无明文 → `GenerateGatewayToken` 随机签发；channelIds/channelOrder 按文件内渠道 id 重映射（被跳过的渠道引用丢弃，≤20） |

请求体上限 4MB（`io.LimitReader`），容错 UTF-8 BOM；`app/format/version` 头不符
即 400。跨实例迁移效果（A29）：完整备份导入新实例后原网关令牌直接可用——
KeyHash 由明文派生，与实例主密钥无关；密钥与代理以目标实例主密钥重新加密。

前端 `BackupModal`（`web/src/components/BackupModal.tsx`，Layout 用户菜单入口）：
导出页签 = 模式单选（完整/纯结构，各带说明）+ 完整模式明文警示 + 原始 fetch
blob 下载（GET 免 CSRF）；导入页签 = 合并语义说明 + Upload.Dragger 选文件
（`beforeUpload` 读文本返回 false，本地 JSON.parse 预校验 + BOM 剥离）+ 结果
**分类表格**（密钥/渠道/令牌 × 新建/复用/草稿/跳过，不适用显示 —）与
warnings 清单 + 「刷新页面查看」。

### 11.4 公开模型汇总（FR-PUB1）

`GET /api/public/models-summary?days=14` 在根路由与 `/healthz` 一起注册，绕开会话与令牌
中间件。只注册 GET。省略 `days` 默认 14，单个十进制整数须在 1～90 内，否则返回 400。
`internal/summary.Query` 沿用请求上下文，在同一个只执行 SELECT 的事务中读取快照。
不调用探测器、熔断认领或远端同步。失败只返回固定错误消息，成功响应带 `Cache-Control: no-store`。

| JSON 字段 | 口径 |
|---|---|
| `usd_cny_rate`、`usd_cny_rate_updated_at` | 仅取 settings 同名键。汇率缺失或无效时此接口回退 7.0，不改变计费配置。更新时间仅接受 RFC3339，缺省为空串。 |
| `window_days`、`generated_at` | 用量天数、生成时刻（Unix 秒），时间范围含两端，排除未来日志。 |
| `models[].model` | 启用目录、启用渠道的 models_json、窗口内 logs.model 三者并集，按名称升序。 |
| `pricing_model`、`currency`、`price_source` | 价目解析统一走 `usage.PriceCatalog`（v1.95 起与计费/目录展示同一条链）：先启用目录关联价目，再模型本名；候选名依次尝试完整名、去掉提供方前缀的裸名、同裸名的 provider/model，多个后缀命中时按完整名字典序取首项。返回命中价目名，未命中保留安全的目录关联名或空串。币种仅接受 USD，来源限 manual、import、LiteLLM、models.dev。 |
| `in_usd_1m`、`cached_usd_1m`、`out_usd_1m`、`in_cny_1m`、`out_cny_1m` | 每百万 token 价，缓存读返回价目原值，缺失单价为 null。输入和输出乘当前汇率，Go 侧 `roundCents` 四舍五入保留两位小数（与 SQL ROUND 逐位同口径）。 |
| `req_count`、`ok_count`、`cost_usd`、`avg_ttft_ms` | 按上游尝试计数。2xx/3xx 且无错误摘要才算成功。输入和输出费用按日志快照相加，缺失计零，总额四舍五入至四位小数。成功尝试的非空 ttft_ms 取均值，无样本为 null。 |
| `channels_total`、`channels_healthy`、`available`、`unavail_reason` | 按启用渠道去重计数，健康数大于 0 即可用，可用时原因为空串。 |
| `agent_channels` | 按模型裸名匹配 claude（claude-*）、opencode（deepseek-*、glm-*、kimi-*）、agy（gemini-4-*）。每项含 available、healthy_models（按名称升序，空数组代表无可用模型）、reason。 |

健康判断独立于用量窗口。按渠道和入站模型对最近 7 天日志分组，按 created_at、id 倒序取最近
三次尝试。冷却中的组合一律为 `breaker_open`。其余组合有成功且晚于熔断开始即判健康，
容忍偶发失败。持续失败按最新状态码和摘要分类。半开待试探时不得凭其他模型的成功恢复。
没有组合日志和熔断记录时，才用渠道 last_ok_at 在 7 天内且 last_error 为空作为健康依据。

多个不可用原因按 `insufficient_balance`（402 或余额不足）、`upstream_unreachable`（断连、
超时或 502～504）、`breaker_open`、`no_recent_success`、`no_enabled_channel` 的顺序取首个命中项。
模型和价目名只接受受限字符的标识，允许提供方前缀和数字版本号，过滤地址和疑似凭据。
公开结构不嵌入持久化实体，原始错误只参与分类，不查询用户、令牌、密钥或代理表。

## 12. 配置项（环境变量）

| 变量 | 默认 | 说明 |
|---|---|---|
| KEYWAY_SECRET | （必填） | 主密钥 32B，base64/hex |
| KEYWAY_DATA_DIR | ./data | SQLite 与数据目录 |
| KEYWAY_PORT | 8080 | 监听端口 |
| KEYWAY_BASE_URL | 空 | 对外地址（OAuth 回调/链接展示） |
| KEYWAY_PROBE_INTERVAL_MIN | 30 | 探测周期（分钟）；v1.5.45 起默认 30（熔断器接管请求路径健康反馈，频率下调省上游额度），≤0 回落 10 |
| KEYWAY_BREAKER_FAIL_THRESHOLD | 3 | 渠道×模型熔断阈值：连续 N 个请求耗尽该渠道该模型的组合尝试后熔断、流量长期走备用渠道；探测成功或手动恢复后切回（v1.5.45） |
| KEYWAY_ATTEMPT_BUDGET | 3 | 单请求组合尝试上限 |
| KEYWAY_KEY_COOLDOWN_S | 60 | 429 默认冷却 |
| KEYWAY_QUOTA_COOLDOWN_S | 3600 | 402 计费限额耗尽的密钥长冷却（秒，≤0 回落 3600）：限额多为天/周级，冷却期内该密钥不再首选（v1.48） |
| KEYWAY_DEFAULT_MAX_TOKENS | 8192 | OI→AN 缺省 max_tokens |
| KEYWAY_BODY_LIMIT_MB | 50 | 请求体上限（docker-compose 部署放宽到 200） |
| KEYWAY_RESPONSE_HEADER_TIMEOUT_S | 1800 | 上游响应头等待超时（秒），0=不限制；对齐 new-api `RELAY_RESPONSE_HEADER_TIMEOUT`。仅覆盖响应头阶段，流式 body 不受影响（不用 Client.Timeout 整体超时，避免切断长流式） |
| KEYWAY_IDLE_STREAM_TIMEOUT_S | 300 | 流式空闲超时（秒，0 关闭）。上游持续无数据超时后关闭连接。除 Gemini 原生入站外，每 15s 发送 SSE 保活注释并在超时时发送提示注释 |
| KEYWAY_LOG_RETENTION_DAYS | 30 | 日志保留期 |
| KEYWAY_PRICING_SYNC_HOURS | 24 | 官方价目远程同步周期（小时，models.dev + LiteLLM；0 关闭；启动先执行一次） |
| KEYWAY_FX_SOURCE_URL | 空 | 覆盖汇率同步源（单一源无回退，自建镜像/测试用；留空用 frankfurter→jsdelivr→er-api 三源回退） |

## 13. 部署

- **Dockerfile 三阶段**：`node:20` 构建 web → `golang:1.23`（CGO_ENABLED=0）构建 →
  `gcr.io/distroless/static`（只含二进制+内嵌前端，暴露 8080，/data 卷，HEALTHCHECK
  /healthz）
- **docker-compose**：单服务 + volume `./data:/data` + 关键环境变量样例
- **反代样例**（README 提供 nginx 配置）：443 TLS、`proxy_buffering off`、
  `proxy_read_timeout 3600s`、支持 chunked——流式必需
- 升级 = 换镜像 tag 重启（自动迁移）；备份 = 停机拷贝 `./data/keyway.db`

## 14. 测试方案

| 层 | 内容 |
|---|---|
| 单元 | convert 金样本 round-trip（§7.5）；错误分类器；attempt plan 排序；**熔断器状态机（阈值/指数退避封顶/半开认领单飞/手动恢复/模型维度隔离，注入时钟）**；**streamguard 帧分类/结局判定/首帧窥探（各方言错误帧与终止标记、错误后置仍计失败、窥探不提交/超时/零数据终止）**；**oauthkey 深模块（singleflight 并发合并、5xx/4xx 退避与软过期保护、401 强制刷新自愈、调用方取消后台落库、SessionStore TTL 清理与上限淘汰、Registry 分发与不支持 kind，v1.6.0）**；AES-GCM/bcrypt |
| 集成 | httptest 模拟上游矩阵：透传/转换、流式分块边界、失败切换链（网络→换线、429→换 key+冷却、402 计费限额→换 key+长冷却+密钥耗尽切渠道、预算耗尽→换渠道→502 透传）、首字节保护、**流内错误事件 e2e（200+SSE 错误事件→首帧窥探无损切渠道，chat/responses 双管线；内容已透传后的错误事件原样透传但计熔断，连续 3 次开闸）**、**熔断 e2e（跳过期间上游零命中/模型维度隔离/全候选旁路/探测恢复切回/手动恢复与越权 404）**、半开单组合试探与切回/探测恢复切回/手动恢复与越权 404）**、按需线路预热（宽松判定含 4xx 记通、节流与 0=关闭开关）、**链路状态 e2e（用户隔离/管理端全量含所有者/熔断叠加与零尝试补行/渠道删除后不可见）** |
| 端到端 | 本地起 keyway + mock 上游，真实 Claude Code（ANTHROPIC_BASE_URL 指向）跑工具调用多轮；Cline 会话内切模型；mihomo socks5 做公共代理打通假"墙外"上游 |
| 探测 | 虚拟延迟注入验证优选排序与退避 |
| 压力 | 50 并发流式 10 分钟（PRD A7）；日志批写在高压下的丢弃行为 |

## 15. 实施计划（里程碑）

| 阶段 | 内容 | 验收（PRD） | 状态 |
|---|---|---|---|
| M1 骨架 | 项目脚手架、配置、DB 迁移、用户/会话/注册、渠道与密钥池 CRUD、令牌签发、透传转发（同协议）+ 流式、异步日志 | A1 A2 A5(部分) A6 A8 A10 | ✅ |
| M2 协议转换 | 双向转换器 + 流式事件映射 + 金样本回归、count_tokens、/v1/models 双格式 | A4 | ✅ |
| M3 优选与切换 | 探测器、line_stats、attempt plan、失败切换、key 轮换冷却、测试按钮 | A9 A11 A15 A16 | ✅ |
| M4 代理与模板 | proxyman（个人+公共池）、流量统计、预制模板 CRUD+从模板新建渠道（v1.5.40 起入口整合进新建渠道弹窗） | A3 A12 A17 A18 | ✅ |
| M5 观测 | 价目表（CRUD/导入导出）、费用快照（计价模式/汇率）、统计页、CSV、管理员用户管理 | A14 | ✅ |
| M6 准入与收尾 | 飞书 OAuth、邀请码、保留期清理、docker 化、README | A13 | ✅ |
| 迭代 | 渠道计价模式、令牌多渠道绑定、耗时指标（A7 压测除外均完成） | — | ✅ |

每阶段完成标准：对应验收项自测通过 + 单元/金样本测试全绿 + gofmt/go vet 干净。
（A7 压测未执行，属运维验证项，部署后按需进行。）

## 16. 风险与对策

| 风险 | 对策 |
|---|---|
| 协议转换长尾字段导致 Agent 行为异常 | §7 决策表冻结 v1 范围；被丢弃字段经 `X-Keyway-Dropped` 响应头暴露；金样本回归持续覆盖 |
| SQLite 写竞争（日志高峰） | WAL + 批量写 + 队列丢弃策略（保转发不保日志）；v1.1 rollup |
| 探测消耗上游额度或触发风控 | 矩阵上限、jitter、失败退避、文档明示、渠道可 manual 关闭探测 |
| 流式内存增长 | 全链路无缓冲透传；仅 usage 抽取按块处理；压测验证 |
| 飞书自建应用不可得 | 密码登录并存；OIDC 列 v2 |
| 单实例故障 | docker restart + 数据落盘；备份规程写入 README |
