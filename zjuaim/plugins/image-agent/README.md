# zjuaim.image-agent — 生图助手插件

把**自定义模型**绑定到一个带内嵌生图工具的 agent。客户端用自定义模型名发起 **chat
completion**（支持流式）请求，网关负责理解意图、调用生图（或**在原图上改图**）、并以 markdown
图片链接返回。

需要 AxonHub 上带 ZJUAIM 生图补丁的构建：补丁 0004 提供响应钩子 `hooks.response` /
`hooks.streamChunk`、宿主 API `ctx.axonhub.images.generate`、公开媒体路由 `/media/<token>`；
补丁 0005 给宿主生图 API 增加可选原图入参（走 `POST /v1/images/edits`），改图能力依赖它。
官方 rc.6 不带这些能力，安装会因为 `response hooks are not enabled` 失败。

## 它怎么工作

```
客户端: POST /v1/chat/completions  { model: "agent.gpt-image-2", messages: [...] }
   │
   ├─ onRequest    命中自定义模型名 → 改写 model 为真实对话模型，注入系统提示词；
   │               追加 generate_image 工具，有历史图片时再加 edit_image 工具；
   │               并把历史里助手消息中的图片（markdown 链接）还原成图片内容块，
   │               挂到对应的 user 消息上（对话模型才真的看得见），agent 记进 ctx.state
   │
   ├─ 上游对话模型回话（普通对话直接透传；要出图时发起工具调用）
   │
   └─ onResponse / onStreamChunk
          拦截工具调用（不发给客户端、也不吃掉客户端自己的工具调用）
          → generate_image: ctx.axonhub.images.generate({model, prompt, size, quality})
            edit_image:     同上去掉 source，宿主改走 images/edits 用原图生成
          → 宿主走正常渠道路由、计费，把图片写进所选 DataStorage，
            返回 /media/<token> 链接（302 跳到存储对象）
          → 把工具调用替换成 ![](链接)，finish_reason 归为 stop
```

流式下工具调用的分片会被累积并隐藏，客户端只看到最终图片 markdown；普通对话逐字透传，
不做缓冲。因此「图片尺寸/画质由工具调用决定」——模型根据用户要求自己填 `size`
（例如用户要「竖版海报」就会得到 1024x1536）。

### 历史图片怎么挂（同一张图在上下文里只出现一次）

模型每轮只能看到文本时，是没法「看图」和「改图」的。插件的做法：

- 每张生成的图挂在它后面那条 user 消息上（也就是针对这张图的下一次请求）；
- **最新的一张图**改挂到最后一条 user 消息上，中间纯文字的回合不带图；
- 更早的图留在自己原本的 user 消息上，不重复出现。

例如「生成图1 → 改图 → 图2 → 提问（文字回答）→ 再改图」时，上下文里的挂载是：
第 2 条 user 带图 1，中间的提问/回答不带图，最后一条 user 带图 2。


## 配置

| 字段 | 说明 |
| --- | --- |
| `model` | 默认 agent 的自定义模型名（客户端请求这个模型名） |
| `chatModel` | 真实对话模型，例如 `gpt-6.2-sol` |
| `imageModel` | 生图模型，例如 `gpt-image-2` |
| `imageSize` | **默认**图片尺寸：模型在工具调用里未指定 size 时使用。内置默认 `1024x1024` |
| `storageId` | 图片写入哪个数据存储（必须是文件型：S3 / fs / GCS / WebDAV）；留空/0 用系统默认存储 |
| `systemPrompt` | 留空用内置提示词（说明何时调用 generate_image） |
| `publicBaseURL` | AxonHub 未配 `server.public_url` 时，用它拼绝对链接 |

页面「生图助手」可以再定义多个 agent（存插件 KV，key = 自定义模型名），每个 agent
可单独设置对话模型、生图模型、默认尺寸和存储；优先级高于配置里的默认 agent。
表单里「留空使用内置」的字段，占位符会显示实际默认值。

## 权限与依赖

- 插件权限：`images`（调用宿主生图）、`read_data_storages`（页面列出可选存储）。
- 生图写入**所选数据存储**；数据库存储放不了图片，页面里已被排除。
- 宿主侧：`/media/<token>` 是公开路由，token 为 HMAC 签名；私有桶会用**预签名 URL**
  302 跳转（明文对象 URL 会 403）。

## 页面主题（务必照做）

`bridge.js` 的 `applyThemeStyle()` 会把宿主设计令牌**内联**写到 iframe 的
`documentElement`，令牌名固定为 shadcn 那一套：`--background` / `--foreground` /
`--card` / `--muted` / `--muted-foreground` / `--border` / `--input` / `--ring` /
`--primary` / `--primary-foreground` / `--destructive` / `--radius` / `--font-sans` /
`--font-mono` / `--shadow-*`。**内联样式优先级高于样式表**。

因此：

- 直接用这些令牌名并给兜底值：`background: var(--background, #f6f7f9)`、
  `color: var(--muted-foreground, #5c6470)`，不要自己定义白底/自定义配色。
- **不要**定义与宿主同名的变量（`--muted`、`--accent`、`--border` …）；宿主一旦注入就会把你的
  值顶掉，出现"浅底浅字"。（0.2.2 之前就是这样：标签、按钮全被宿主的浅灰覆盖。）
- `color-scheme` 由宿主内联设置，页面无需自行切主题（参考 channel-fingerprint 的 style.css）。

## 打包

```bash
# 打包（在仓库根目录执行；也可以直接走 CI 的 plugins 任务产物）
docker run --rm -v "$PWD":/src -v "$PWD/zjuaim/plugins/image-agent":/plugin \
  -w /src -e GOPROXY=https://goproxy.cn,direct golang:1.27.5-alpine3.24 \
  sh -c 'go -C cmd/pack-plugin run . /plugin/plugin -o /plugin/dist/zjuaim.image-agent-<version>.axplugin'
```

产物：`dist/zjuaim.image-agent-<version>.axplugin`。安装后申请 `images` + `read_data_storages`
权限并启用。升级若扩大了 `streamChunk` 等启用范围，`installPlugin` 会先返回升级预览，
需带完整授权集合再调一次（`zjuaim/deploy/install-plugin.sh` 已按此实现）。

## 局限

- 生图是同步的：一次生图会占用该请求的响应钩子直到完成（生成较慢时首字延迟明显）。
- 插件会给命中 agent 的请求**追加** `generate_image`（始终）与 `edit_image`（有历史图片时）
  两个工具；客户端自带的工具不受影响（插件只处理自己的工具调用，客户端的调用原样透传），
  但模型可能因此多出可调用工具。用户在客户端自行指定 `tool_choice` 时会按上游语义处理。
- 历史图片以 `/media/<token>` 链接形式挂在 user 消息上，需要上游能访问到宿主地址；链接是公开
  路由，302 跳到存储对象（私有桶为预签名 URL）。
- 图片存储在**所选** DataStorage 上；markdown 链接经 AxonHub `/media` 302 跳转，
  因此换桶/改 endpoint 不影响已发出的链接。
