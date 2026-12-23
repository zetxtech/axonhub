# 实测备注（2026-12-17）

- hub.oaifree.com（Linux DO HUB）：直接 API 请求被 `resp_freeblock000` 占位话术
  拦截（自称"仅限主流 Coding 客户端"），usage.prompt_tokens 伪报为 0；
  **不适合**做分词器指纹，探针会如实标记"计数不可归因"。
- coarena.ai 处于 maintenance_mode（全接口 503）。
- aihub.dog / apihub.agnes-ai.com：curl/python TLS 指纹被挡（SSL_ERROR_SYSCALL），
  Go 栈可正常握手——插件探针（Go 宿主）不受影响。
- inference.dahl.global 与 integrate.api.nvidia.com 偶发 503/流中断，
  重试通常恢复。
- Agnes 渠道配置了专属出站代理（11.11.11.30:17890）；插件探针不使用渠道代理，
  直连不可达时会如实报告网络错误。
