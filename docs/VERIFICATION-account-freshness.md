# 账户数据实时查询修复

本次修复包含在本地 `0.3.20` 签名包中。此次打包尚未向 GitHub 发布或升级宿主。安装包校验信息见 [v0.3.20 验证记录](VERIFICATION-plugin-v0.3.20.md)。

## 智商检测同步修复

智商检测的「刷新」改为显式命令：立即重新读取宿主账号目录，并为通过宿主账号状态筛选的账号重新确认检测模型。此前按钮只读取状态快照，目录需等待后台约 30 秒更新。新命令不发送检测题，不改变调度或检测计划，保留两项功能的未保存草稿。普通状态轮询继续被动读取。

刷新会取消旧目录请求，使旧账号快照与模型确认失效，并按任务所有权及代际阻止旧请求覆盖新结果。刷新失败清除旧列表，命令绑定运行实例并防止重复执行；管理连接变化同样使旧目录和模型确认失效。

## 关于与说明同步

「关于」区分正在运行的插件版本与 GitHub 最新正式发布版本。相同时显示「已是 GitHub 最新发布版本」；本地版本较高时显示「当前版本高于 GitHub 最新发布版本」，并列出 GitHub 版本号，不提示降级。版本比较和桌面「关于」回归通过。

README、智商检测说明、合并插件说明及插件内两项功能的「使用说明」均已同步刷新行为、数据缺失和失败规则、草稿保留及版本来源。本地 [0.3.20 安装包](../releases/iq-guard-0.3.20.s2plugin) 包含这些同步后的功能与说明。

## 原因与行为

- 已复现账号仓库用历史操作中的封禁状态、套餐和到期覆盖更新资料，而平台账号显示不同结果。
- 原「查询套餐」仅读取宿主保存的 OAuth 字段。原宿主用量接口即使要求主动查询，仍可能在失败时返回历史数据。
- 「查询套餐」「查询用量」使用宿主已有的 OpenAI 实时配额接口，检查本次查询时间和查询前后的账号身份。缺失的套餐到期时间显示未知。
- 「平台账号」和「账号仓库」的「刷新」先重新读取宿主目录，再向上游查询身份可唯一匹配的账号，每次最多同时查询 4 个账号的套餐和用量。单号失败显示未知及明确提示，其他账号仍可展示本次成功结果。邮箱缺失、重复或身份冲突时，该账号的实时套餐和用量显示未知。
- 两张列表共用身份和时间规则；新查询不会被历史操作、同邮箱重建账号或同秒内较早的失败覆盖。刷新保留未保存草稿。
- 宿主地址或管理密钥变化后隔离内存与内置执行器的持久化资料。原任务文件保留，不自动重放待核验操作。

## 验证

```powershell
$env:GOCACHE = Join-Path (Get-Location) '.tools/go-build-cache'
$env:GOMODCACHE = Join-Path (Get-Location) '.tools/go-mod-cache'
.\.tools\go\bin\go.exe test ./internal/... ./integration

$env:ACCOUNT_FRESHNESS_ONLY = '1'
$env:UI_VERIFICATION_DIR = Join-Path (Get-Location) '.tools/ui-account-freshness'
node tools/ui-test/smoke.cjs
Remove-Item Env:ACCOUNT_FRESHNESS_ONLY
$env:WAREHOUSE_ACTIONS_ONLY = '1'
node tools/ui-test/smoke.cjs
Remove-Item Env:WAREHOUSE_ACTIONS_ONLY
$env:IQ_FRESHNESS_ONLY = '1'
$env:UI_VERIFICATION_DIR = Join-Path (Get-Location) '.tools/ui-iq-account-freshness'
node tools/ui-test/smoke.cjs
Remove-Item Env:IQ_FRESHNESS_ONLY
$env:ABOUT_ONLY = '1'
$env:UI_VERIFICATION_DIR = Join-Path (Get-Location) '.tools/ui-about-version-source'
node tools/ui-test/smoke.cjs
```

Go 测试、真实 SDK 子进程链路及上述四项桌面回归通过。回归覆盖宿主旧套餐与上游新套餐、真实零用量、单号失败、取消刷新、跨连接隔离、同秒重试、重建账号、资料隐藏与草稿保留。智商检测额外覆盖即时读取新账号、重新确认模型、旧响应拒绝、单号检测后刷新和刷新失败；「关于」覆盖版本相同、本地版本较高、有新版本及检查失败。

测试使用本地接口夹具，尚未在实际部署和真实 OpenAI 账号上联调。掉线巡检后台定时目录读取仍展示宿主记录；需要本次上游套餐和用量时使用「平台账号」「账号仓库」的「刷新」或单号查询。首次使用连接隔离目录后，旧目录的待核验操作仍保留原文件，不会自动迁入或重放。
