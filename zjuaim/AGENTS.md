# AGENTS.md — 复现契约（给另一个实例上的 AI）

目标：在一台新实例上，从本仓库（AxonHub 源码树）复现 ZJUAIM 的 AxonHub 生产定制
（定制镜像 + 指纹检测插件 + 服务器侧引擎 + 辅助工具 + 生图助手），并通过文末验收清单。

阅读顺序：`zjuaim/README.md`（总览）→ 本文件（步骤）→ `zjuaim/plugins/channel-fingerprint/README.md`、
`zjuaim/plugins/image-agent/README.md`（组件细节）；引擎配方与 README 在
`zjuaim/engines/fingerprint-engines/`。

## 硬性规则

1. 不编造凭据：数据库口令、域名、管理员身份都来自运维方；本仓库不含任何密钥。
2. 不改动引擎里 vendored 的上游代码（除打包适配）；升级上游时整体替换并保留 LICENSE。
3. 不再使用补丁文件：定制改动就是 `stable` 分支上的提交，升级靠 `git rebase --onto`。
4. 每步失败先读输出再动手。

## 需要替换的实例变量

| 变量 | 说明 | 出现位置 |
| --- | --- | --- |
| `<HOST>` | 部署域名（生产为 `aiapi.zjuaim.com`） | `zjuaim/deploy/docker-compose.yml` 的 traefik 标签；引擎目录 `docker-compose.yml` 的 traefik 标签；插件配置 `dubiasURL`/`veridropURL` |
| `<DB_PASSWORD>` | AxonHub 数据库口令 | `zjuaim/deploy/.env`（从 `.env.example` 复制） |
| `web` 网络 | traefik 共用的 docker external 网络 | 两个 compose 各自声明；不用 traefik 时换成端口映射（见引擎 README） |

## 步骤

### 0. 前置检查

```bash
docker version && docker compose version && git --version && curl --version
docker network inspect web >/dev/null 2>&1 || echo "没有 traefik 的 web 网络：按各 README 的端口映射替代方案调整"
```

### 1. 获取 AxonHub 镜像

二选一：

```bash
# CI 产物（build-image.yml 推送到 GHCR）
docker pull ghcr.io/<owner>/axonhub:zj-prod
docker tag ghcr.io/<owner>/axonhub:zj-prod looplj/axonhub:v1.0.0-rc.6-zjuaim3

# 或者本地从源码构建（等价于 CI 步骤，缓存复用 zjuaim/build/.build/.cache）
zjuaim/build/build-image.sh --tag looplj/axonhub:v1.0.0-rc.6-zjuaim3
```

- 预期：末尾输出 `done. image: looplj/axonhub:v1.0.0-rc.6-zjuaim3`。
- 脚本做的事：`git archive <ref>` 导出源码 → node:22-alpine 内 pnpm 构建前端 → 拷入
  `internal/server/static/dist`（go:embed 源）→ golang:1.27.5 容器内构建后端并跑 SSE
  依赖校验 → 以官方 rc.6 镜像为基底组装（`zjuaim/build/Dockerfile`）。
- 网络不畅时：`GOPROXY` / `NPM_REGISTRY` 可覆盖；拉基础镜像失败请配置 docker 镜像加速。

### 2. 部署 AxonHub

```bash
cd zjuaim/deploy
cp .env.example .env && vi .env          # 设置强口令
vi docker-compose.yml                    # Host(`<HOST>`) 换成你的域名
docker compose up -d
curl -s http://127.0.0.1:8090/health || curl -s https://<HOST>/health
```

- 预期：`/health` 返回 200；日志无 ERROR；首次启动自动建库迁移。
- 注意：容器只监听 8090，由 traefik（或你的反代）对外。`config.yml` 无需改动。

### 3. 启动检测引擎

（引擎配方在本仓库 `zjuaim/engines/fingerprint-engines/`；镜像由 `build-engines.yml` 推到 GHCR）

```bash
cd zjuaim/engines/fingerprint-engines
docker compose pull && docker compose up -d        # 本地构建改用 docker compose up -d --build
curl -s https://<HOST>/fp-dubias/healthz     # {"ok":true,...}
curl -s https://<HOST>/fp-veridrop/healthz
```

- 预期：两个 healthz 正常；traefik 标签用路径前缀 + strip-prefix（priority 200），不需要新 DNS。
- Dubias 参考库（32 MB）随旧仓库分发，构建时拷入镜像内 `/data`，运行期不联网。

### 4. 打包、安装并授权插件

```bash
# 打包（或用 CI build-image.yml 的 plugins artifact）
go -C cmd/pack-plugin run . "$PWD/zjuaim/plugins/channel-fingerprint/plugin" \
  -o "$PWD/zjuaim/plugins/channel-fingerprint/dist/zjuaim.channel-fingerprint-0.3.2.axplugin"
go -C cmd/pack-plugin run . "$PWD/zjuaim/plugins/image-agent/plugin" \
  -o "$PWD/zjuaim/plugins/image-agent/dist/zjuaim.image-agent-0.3.0.axplugin"

cd zjuaim/deploy
TOKEN="$(./make-admin-token.sh)"             # 从数据库签发短时管理员 JWT
BASE_URL=https://<HOST> TOKEN="$TOKEN" ./install-plugin.sh \
  ../plugins/channel-fingerprint/dist/zjuaim.channel-fingerprint-0.3.2.axplugin

# 生图助手（依赖响应钩子、宿主生图 API、/media 路由与改图）
BASE_URL=https://<HOST> TOKEN="$TOKEN" \
  PLUGIN_ID=zjuaim.image-agent \
  GRANTED_PERMISSIONS='images,read_data_storages' \
  GRANTED_NETWORK='' \
  ./install-plugin.sh ../plugins/image-agent/dist/zjuaim.image-agent-0.3.0.axplugin
```

- 脚本会：上传 `.axplugin`（同 id 即原地升级）、查询插件 gid、授予
  `read_channels` + `write_channels` + 网络 `^https://.+$` 并启用。
- 生图助手需要 `images` + `read_data_storages` 权限；安装后在插件配置里填「自定义模型名 / 对话模型 / 生图模型 / 生图存储 ID」，
  或在插件页「生图助手」里添加更多 agent。
- 推荐用 `./set-agents.sh` 一次性绑定整套 agent（可重复执行，等同更新）：
  `BASE_URL=... TOKEN="$TOKEN" ./set-agents.sh`，默认 11 个生图模型 →
  `agent.<生图模型名>`（对话模型 `gpt-6.2-sol`，存储 `STORAGE_ID`，默认 2）：
  `gpt-image-2`、`gpt-image-2.5`、`gpt-image-2.5-flare`、`gpt-image-2.5-sunburst`、
  `gpt-image-2.6`、`gpt-image-2.6-flare`、`gpt-image-2.6-sunburst`、
  `nano-banana-2.1`、`nano-banana-3`、`gemini-3-pro-image`、`gemini-3-pro-image-preview`。
  用 `CHAT_MODEL` / `STORAGE_ID` / `MODELS` / `VIRTUAL_CHANNEL_NAME` 覆盖默认值。
- `agent.*` 要能出现在控制台的模型下拉框（API Key「允许的模型」等），必须声明在**启用渠道**的
  `supportedModels` 上——下拉框的数据源是启用渠道的模型列表，不是插件 KV。脚本会维护一个**专用虚拟渠道**
  （默认名 `ZJUAIM 生图 Agent（虚拟渠道）`，首次运行创建并启用，base URL 指不可达地址）专门发布这些
  模型名：它不会收到真实请求（请求钩子会在选路前把 `agent.*` 改写成对话模型）。**不要**把虚拟模型写到
  业务渠道的模型列表上。（`appendSupportedModels` 在 biz 层未实现，脚本取现有列表合并后整表提交。）
- 图片链接：配置了 `server.public_url` 时宿主直接给绝对地址，否则在插件配置
  `publicBaseURL` 里填部署域名；生图结果写入**所选 DataStorage**，必须是文件型
  （S3/fs/GCS/WebDAV）——生产默认存储是数据库存储，需在 agent 里显式选 S3 存储的 ID。
- 若部署域名不是 `aiapi.zjuaim.com`：在控制台插件配置里把 `dubiasURL` / `veridropURL`
  改为 `https://<HOST>/fp-dubias` 与 `https://<HOST>/fp-veridrop`。
- 授权说明（必须保留）：`write_channels` 只用于读取渠道已保存的密钥（AxonHub GraphQL 的
  渠道凭据字段挂在写 scope 下），插件代码中没有任何写渠道操作。

### 5. （可选）辅助工具

```bash
python3 zjuaim/tools/default-template/manage_default_template.py plan     # 默认模板对账（详见其 README）
```

### 6. 验收清单

1. `GET /health` 200；`/app/axonhub version` 输出 `v1.0.0-rc.6`。
2. 控制台「插件市场」正常加载（gh-proxy 镜像提交生效）。
3. 渠道列表行「⋯」菜单出现「指纹检测」；点击后插件页渠道与模型已预选（深链接提交生效）。
4. `fp-dubias /healthz`、`fp-veridrop /healthz` 均返回 ok。
5. 插件页跑一次 GPT 系渠道（本地快检+Dubias）：出报告，含「真伪与行为 / 能力项 / 协议与计费」
   三段；Dubias 段给出参考库排名。
6. 对 Claude 渠道跑本地快检：不出现分词器/函数调用项（按模型类型选组生效），并提示加密深度项
   由 Veridrop 引擎执行。
7. （生图助手）`POST /v1/chat/completions`，`model` 用 `agent.<生图模型名>`、`stream: true`、
   内容为「生成一张 XXX 图」：返回内容里是 `![](http://<HOST>/media/<token>)`，
   浏览器打开该链接 302 跳到存储对象。

全部通过即复现完成。

## 常见坑

- GitHub 直连不稳：Go 用 goproxy.cn，npm 用 npmmirror（可换）。
- `go vet` 会撞上游自身测试文件的 copylocks 警告 —— 上游构建流程不跑 vet，构建脚本也未包含。
- rc.5 → rc.6 数据库无需迁移（启动日志 `skipping migration`），降级 rc.5 前请先导出数据。
- 插件升级同 id 原地替换，授权自动保留；改过 manifest 的配置字段默认值时注意核对 config。
