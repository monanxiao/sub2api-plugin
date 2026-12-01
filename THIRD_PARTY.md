# 第三方来源

`third_party/sub2api/pkg/pluginapi/v1` 原样复制自 Wei-Shaw/sub2api `v0.2.26`，commit `9494105c7e350937a61bd78b3f913a5a10867f58`。

保留 SDK 的 runtime.go、plugin.proto、plugin.pb.go、plugin_grpc.pb.go 和上游 LGPL-3.0 LICENSE。独立 go.mod 仅用于隔离宿主其余依赖，不修改协议生成代码。

其他依赖及其准确版本由 go.mod、go.sum 固定。插件代码与完整 SDK 源码随项目源码提供，以支持重新编译、更换 SDK 与链接。

自动登录执行器使用 Playwright 1.65.1 和 proxy-chain 3.0.3（Apache-2.0），精确版本和完整性由 `login-worker/package-lock.json` 固定。TOTP 使用 Node.js crypto 并按 RFC 6238 验证。

浏览器私有运行依赖来自 Alpine 官方 v3.21，包版本、许可证、下载地址和 SHA-256 记录在 `assets/runtime-amd64.json`、`assets/runtime-arm64.json`。插件按清单下载并校验，不向宿主系统安装软件包。来源验证工具在 `tools/runtime-bundle/`。
