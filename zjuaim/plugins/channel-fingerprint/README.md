# 渠道指纹检测（zjuaim.channel-fingerprint）

AxonHub 插件：一键探测某个渠道 + 某个模型的真伪。页面在控制台「插件 → 渠道指纹检测」，
对渠道上游发送原子探针，组合三类引擎给出带证据的判定报告，并保存在插件 KV 中供回溯。

思想参考 Linux DO 社区的模型指纹检测生态（hub.oaifree、Dubias、Veridrop 等）：
委托回复内容不可信，但**分词器计数差值、数字采样分布、协议行为与加密签名**能泄露真实后端。

## 三个引擎

| 引擎 | 运行位置 | 判据 | 成本 / 耗时 |
| --- | --- | --- | --- |
| 本地快检 | 插件经宿主 fetch 直连上游（15 秒/请求） | 按模型类型选组：分词器计数差值（7 参考词表）、响应形状（id/model/usage/完整性）、函数调用、结构化输出、logprobs、流式一致性、Token 用量、错误文案、/models | 免费，约 10–30 秒 |
| Dubias 数字指纹 | 服务器侧 fp-dubias（lmfpd-sdk，83 模型参考库） | 让模型即兴写 292–332 个整数 ×3 轮，与参考库比 Hellinger/有序分块/排序特征 | 生成费用极小，约 30–120 秒 |
| Veridrop 协议检测 | 服务器侧 fp-veridrop（mintpop-veridrop 自托管） | 12 项协议/行为检查；Claude 协议含 thinking 服务端加密签名（中转无法伪造） | 约 $0.05–0.5 由渠道 Key 支付，30–75 秒 |

## 架构：插件只是连接器

本地探针由 AxonHub 的渠道请求接口执行。插件只提交所选渠道、密钥、模型和探针内容，服务端复用
实际渠道的端点、模型映射、原生协议转换、请求覆盖和 HTTP 配置，保留原始响应及独立的统一解析结果。
按 AxonHub 核心的聊天请求能力与所选模型的端点配置决定支持范围，而不是按渠道名称维护独立白名单。支持 API Key 类型的文本 HTTP 渠道。
沿用插件已有渠道授权和 HTTPS 网络授权，不跨渠道回退，收到 401/403 即停止。需要特殊签名、隐藏 OAuth
凭据或专用连接器的渠道，以及非文本服务，不运行该文本探针。
Dubias 的题目与评分由自托管引擎提供，采样通过 AxonHub 同一原生渠道执行，适用于宿主支持的文本 HTTP 生成协议，保留原模型映射、请求覆盖和网络配置；采样只需要完整文本，宿主自动按渠道政策处理原生流式和非流式响应。引擎不接收渠道密钥或 URL。Veridrop 的完整 OpenAI/Gemini 兼容协议套件仍要求 Chat Completions 原生端点，Responses-only 等渠道明确标注不适用，不探测其他协议。

本地测试（不访问任何上游）：`node zjuaim/plugins/channel-fingerprint/tests/channel-probe.test.cjs` 与 `node zjuaim/plugins/channel-fingerprint/tests/dubias-native-probe.test.cjs`。

- 插件本身**不执行**服务器侧检测：它是连接器，负责编排探针、渲染报告、存 KV。
- `Dubias` 与 `Veridrop` 是**独立部署的服务**（各自一个 docker 服务，独立于 AxonHub 与本仓库）。
  Dubias 的样本由宿主收集，评分服务只接收题目回答；Veridrop 使用自身支持的检测接口。**引擎不可用时本地快检照常**，报告里标注该段不可用。
- 引擎地址在插件配置里改（`dubiasURL` / `veridropURL`，留空用默认）；插件页「检测引擎」处会显示
  当前生效的两个地址及其来源（插件配置 / 默认）。默认指向生产实例的
  `https://aiapi.zjuaim.com/fp-dubias` 与 `/fp-veridrop`；部署到其它实例时改成自己的地址。
- 引擎的构建配方在本仓库 `zjuaim/engines/fingerprint-engines/`：上游 `Ikaleio/dubias`（MIT，
  参考库）与 `mintpopai/mintpop-veridrop`（AGPL-3.0）都没有现成的镜像或 Dockerfile，我们只维护
  自己的薄封装（sidecar）与 Dockerfile，镜像由 CI 推到 GHCR；参考库按 pin 提交在构建时取。

## 实测样本（2026-12-17）

| 渠道 · 模型 | 本地快检 | Dubias | Veridrop |
| --- | --- | --- | --- |
| AIHub Gpt 0.1 · gpt-6.2-sol | 分词器 o200k 精确命中（L1=0） | **预测 gpt-6.2-sol，置信度 99.7%**（前 5 全 GPT 家族） | 94.75 marginal（协议规范性一项未过） |
| AIHub Claude 0.85 · claude-opus-4-6 | 词表未收录；响应 id 为 `msg_01…` | — | **92.3 passed，加密级验证：thinking signature 真实签名（1016 字符）** |
| Dahl · deepseek-v4-flash | 分词器命中 DeepSeek（L1=0） | 该模型对非付费账号限流 HTTP 429，未能完成 | — |
| Nvidia · nemotron-3.5-bolt | 未收录词表（自研） | — | — |

参考实测数据在 `dataset/probes-live/`。

## 按模型类型选择检查项（对齐标准检测套件，v0.3.0 起）

标准做法是按声称的模型类型跑各自的检查套件（GPT / Claude / Gemini 的套件不同）。
本地快检现在按此执行，报告按「真伪与行为 / 能力项 / 协议与计费」三段呈现：

| 检查项 | GPT 系（OpenAI/DeepSeek/Qwen/GLM/Llama/Mistral） | Claude | Gemini |
| --- | --- | --- | --- |
| 基础请求 | ✓ | ✓ | ✓ |
| 分词器指纹 | ✓（有参考词表时） | –（无公开词表） | – |
| 模型响应形状（响应 id / model 字段 / 用量字段 / 响应完整性） | ✓ | ✓ | ✓ |
| 函数调用 | ✓ | –（Claude 套件无此项） | ✓ |
| 结构化输出 | ✓ | ✓ | ✓ |
| logprobs | ✓ | – | – |
| 流式一致性（流式拼接 vs 非流式对照） | ✓ | ✓ | ✓ |
| Token 用量（计费字段校验；total 与 prompt+completion 相差 ≤7% 视为正常口径差异） | ✓ | ✓ | ✓ |
| 协议行为（错误文案指纹） | ✓ | ✓ | ✓ |
| 模型列表（/models） | ✓ | ✓ | ✓ |

- Claude 的加密级深度项（**思维签名验证**、身份一致性、行为签名、PDF 识别、长上下文
  真实性）属于 Veridrop 引擎的 Claude 协议套件；本地快检检测到声称 Claude 且未勾选
  Veridrop 时会给出对应提示。
- 身份自述类检查（问模型"你是谁"）已从本地快检移除：拒答是常态，且极易被上游注入的
  系统提示污染，不属于客观指纹。标准套件中的「身份一致性」由 Veridrop 引擎以其自有
  评分（低权重）执行。

## 已知限制

- 本地探针 15 秒/请求：慢上游（推理模型、繁忙中转）会导致分词器探针跳过或超时。
- Veridrop 完整原生协议套件的直连模式使用渠道 Base URL。Dubias 与本地快检使用 AxonHub 选定渠道的原生 HTTP 客户端和现有网络授权。
- 中转可能改写请求、伪报 usage；Dubias 不依赖 usage 但对"不像语言模型"的回答有序列形状门控。
- Dubias 排名是参考库内闭集排序（83 个模型），库外模型会得到"最接近"候选；Veridrop 的
  OpenAI/Gemini 侧只有协议级验证，Claude 侧的 thinking signature 才是加密级证据。
- 部分站点（如 hub.oaifree 系）拦截非客户端流量并伪报用量，本地探针会如实标注"计数不可归因"。

## 构建与发布

前置：本仓库根目录（含 `cmd/pack-plugin`）。

```bash
# 1)（可选）重建分词器数据集：见 dataset/ 下脚本注释，需要 .pylibs 与 dataset/tokenizers/
cd zjuaim/plugins/channel-fingerprint
docker run --rm -v $PWD:/work -w /work/dataset \
  -e TIKTOKEN_CACHE_DIR=/work/.tiktoken-cache -e PYTHONPATH=/work/.pylibs \
  python:3.12-slim python build_dataset.py

# 2) 打包（在仓库根目录执行）
docker run --rm -v "$PWD":/repo -v "$PWD/zjuaim/plugins/channel-fingerprint":/plugin \
  -v axonhub-gomod:/go/pkg/mod -v axonhub-gobuild:/root/.cache/go-build \
  -w /repo -e GOPROXY=https://goproxy.cn,direct golang:1.27.5-alpine3.24 \
  sh -c 'go -C cmd/pack-plugin run . /plugin/plugin -o /plugin/dist/zjuaim.channel-fingerprint-<ver>.axplugin'
```

安装/升级（admin JWT，multipart 上传）：

```bash
curl -sS -X POST https://aiapi.zjuaim.com/admin/graphql \
  -H "Authorization: Bearer $TOK" \
  -F "operations={\"query\":\"mutation(\$file: Upload!){ installPlugin(file: \$file){ plugin { pluginID version enabled } } }\",\"variables\":{\"file\":null}}" \
  -F 'map={"0":["variables.file"]}' -F "0=@dist/<ver>.axplugin;type=application/zip"
```

版本只在 `manifest.json` 里递增；同 id 上传即原地升级，授权与配置自动保留。
仅当 manifest 的权限/网络/页面等发生变化时才需要前端确认 preview；新增配置字段无需确认。

## 授权说明（安装时）

- `read_channels`：读取渠道列表与模型映射。
- `write_channels`：**仅用于读取渠道已保存的密钥**（渠道凭证明文在 GraphQL 层面要求该
  scope；插件不执行任何渠道修改）。
- `network` = `^https://.+$`：本地探针需要访问任意渠道的 https 地址；服务器引擎地址
  （aiapi.zjuaim.com 路径）也在此范围内。
- 手动填写的密钥只存在于本次页面会话；服务器引擎把密钥保存在内存中直至任务结束，
  不写日志不落盘；报告只保存计数差值、排名与文本样本，不包含密钥。

## 第三方归属

- Dubias（数字指纹引擎，`fp-dubias`）：[Ikaleio/dubias](https://github.com/Ikaleio/dubias)，MIT。
  参考银行数据来源同一仓库（`data/unified_bank.json` + `data/shared_detector.bin`）。
- Veridrop（协议检测引擎，`fp-veridrop`）：[mintpopai/mintpop-veridrop](https://github.com/mintpopai/mintpop-veridrop)。
  自托管构建配方见 `zjuaim/engines/fingerprint-engines/veridrop/`。
