# ZJUAIM AxonHub

本仓库是 [looplj/axonhub](https://github.com/looplj/axonhub) 的 ZJUAIM 定制源码树：上游
`v1.0.0-rc.6` 完整源码 + 我们的 5 个定制提交（不再以补丁文件维护）+ `zjuaim/` 下的部署、
插件与工具。许可：Apache-2.0（见仓库根 `LICENSE`）。

## 目录

| 路径 | 内容 |
| --- | --- |
| 仓库根 | AxonHub 源码（上游 + 定制提交，见 `git log`） |
| `zjuaim/deploy/` | 生产 compose / config / 插件安装与 agent 绑定脚本 |
| `zjuaim/plugins/` | 插件源码：`channel-fingerprint`、`image-agent`（`dist/*.axplugin` 不入库，由 CI 或打包命令生成） |
| `zjuaim/tools/` | 辅助工具（默认模板对账） |
| `zjuaim/build/` | 本地镜像构建脚本 `build-image.sh` 与运行镜像 `Dockerfile` |
| `.github/workflows/build-image.yml` | CI：前端 → 后端 → 镜像 → GHCR；插件打包为 artifact |
| `.github/workflows/upstream-drift.yml` | 每周把我们的提交 rebase 到最新上游 tag 的探测 |
| `.github/workflows/build-engines.yml` | 构建两个指纹引擎镜像并推 GHCR |
| `.github/workflows/prune-packages.yml` | 清理 GHCR 上已废弃的镜像版本（固定清单，保护 latest/stable） |

指纹检测引擎（Dubias + Veridrop）是独立的部署组件：**构建配方**在
`zjuaim/engines/fingerprint-engines/`（几十 KB），镜像由 CI 推到 GHCR，部署即
`docker compose pull && up -d`；参考库等大文件构建时按 pin 提交从上游取，不随仓库分发（见 `NOTICE.md`）。

## 定制提交

1. `ZJUAIM baseline customizations` — 目录输入模态过滤路由、用户缓存失效、模型设置 UI、overlay guard、构建元数据
2. `Route plugin market GitHub fetches through the gh-proxy mirror`
3. `Add channel-row fingerprint entry with plugin deep-link context`
4. `Open plugin response hooks and add host-side image generation with stable media links`
5. `Add host-side image editing in the plugin images API`
6. `Fall back to an unscoped lookup when a request is outside the current project` — 修复"请求详情"跨项目打开时报 `Could not resolve to a node with the global id of '…'`

## 构建

### CI（GitHub Actions）

push 到 `stable`（或 `v*` tag、手动 `workflow_dispatch`）触发 `build-image.yml`：

- 缓存：`actions/setup-go`（Go module + build cache）、`actions/setup-node`（pnpm store）、
  `docker/build-push-action`（`type=gha` 层缓存）
- 镜像：`ghcr.io/<owner>/<repo>:<tag|branch|sha>`；插件包作为 `plugins` artifact
- 首次发布后若需匿名拉取：仓库 Settings → Packages 把包设为公开，或先 `docker login ghcr.io`

### 本地

```bash
zjuaim/build/build-image.sh --tag looplj/axonhub:v1.0.0-rc.6-zjuaim3
```

与 CI 同样的步骤（前端 → 后端 → 组装镜像），在容器内构建，缓存位于
`zjuaim/build/.build/.cache`。

### 打包插件（本地）

```bash
# --user 避免容器以 root 写包文件（否则要 sudo 改属主）
docker run --rm --user "$(id -u):$(id -g)" -e HOME=/tmp -e GOPROXY=https://goproxy.cn,direct \
  -v "$PWD":/src -w /src golang:1.27.5-alpine3.24 \
  sh -c 'go -C cmd/pack-plugin run . /src/zjuaim/plugins/<插件>/plugin -o /src/zjuaim/plugins/<插件>/dist/<id>-<版本>.axplugin'
```

## 插件市场

本仓库自带市场索引：`zjuaim/plugins/registry.json`。`internal/server/plugin/market.go` 的
`MarketIndexURL` 指向它（`raw.githubusercontent.com/zetxtech/axonhub/stable/...`），因此：
我们的两个插件与上游社区插件一起出现在控制台「插件市场」里，市场安装会下载本仓库
`zjuaim/plugins/*/dist/` 下的包并按索引里的 sha256 校验。（索引与包都在 GitHub 上，运行时
自动走 `gh-proxy.com` 镜像。）

发布新版本：

```bash
go -C cmd/pack-plugin run . "$PWD/zjuaim/plugins/<插件>/plugin" \
  -o "$PWD/zjuaim/plugins/<插件>/dist/<id>-<新版本>.axplugin"    # 产物入库
python3 zjuaim/tools/market/sync-registry.py                     # 刷新索引（版本/sha256/URL）
git add -A zjuaim/plugins && git commit -m "..." && git push     # 推送后市场立即可见
```

`sync-registry.py` 会把上游社区条目一起并入（默认经 gh-proxy 拉取
`looplj/axonhub-plugins` 的 registry），所以我们的市场是「上游 + 我们」的超集；上游新增插件由
`.github/workflows/market-sync.yml` 每周同步（该定时任务只在默认分支上触发，把默认分支设为
`stable` 后才会自动跑，也可以手动 dispatch）。

## 架构：连接器与服务分离

- **插件 = 连接器**：`zjuaim.channel-fingerprint` 与 `zjuaim.image-agent` 都跑在 AxonHub 的
  JS 沙箱里，只做编排（本地快检、请求改写、报告、KV）。第三方检测/生图等耗时工作由
  **独立部署的服务或上游 API** 完成。
- **服务地址可配**：指纹插件的 Dubias / Veridrop 引擎地址在插件配置里改
  （`dubiasURL` / `veridropURL`），插件页会显示当前生效地址；引擎不可用时本地快检照常。
- **引擎配方在本仓库**：`zjuaim/engines/fingerprint-engines/`（几十 KB）。上游 `Ikaleio/dubias`（MIT）与
  `mintpopai/mintpop-veridrop`（AGPL-3.0）都没有现成镜像，镜像由 `build-engines.yml` 构建并推到 GHCR
  （`ghcr.io/zetxtech/axonhub-fingerprint-*`），部署即 `docker compose pull && up -d`；仓库里不存 32 MB 参考库，
  构建时按 pin 提交取并校验 sha256。
- **插件不能自动部署服务**：AxonHub 插件沙箱没有执行命令 / 启动进程 / 访问 docker 的能力，
  这是刻意的安全边界；"装齐服务"只能在部署层做（镜像 + compose pull/up）。

## 推送与上游同步

```bash
# 推到一个新仓库，或先点 GitHub 的 Fork 再推到自己的 fork（仓库名需为 axonhub）
git remote add origin git@github.com:<owner>/axonhub.git
git push -u origin stable

# 同步上游（根提交是快照导入，--onto 会重放我们的提交）
git remote add upstream https://github.com/looplj/axonhub.git
git fetch upstream --tags
BASE=$(git rev-list --max-parents=0 HEAD)      # 首次；之后用上一个上游基点 tag
git rebase --onto v1.0.0-rc.7 "$BASE" stable
```

`upstream-drift.yml` 每周自动做同样的探测：干净则绿，有冲突则红并把冲突文件写进
job summary。

## 部署

见 `zjuaim/deploy/README.md` 与 `zjuaim/AGENTS.md`（完整复现契约）。
