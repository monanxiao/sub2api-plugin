# sub2api 智商检测与自动登录

本项目只维护一个合并插件：`local.iq-guard`，版本 `0.3.2`。智商检测与自动登录共用一个加载入口，两项功能分别配置、分别开关。

唯一安装包为根目录的 `iq-guard-0.3.2.s2plugin`，发布者公钥配置为 `publisher-config.yaml`，校验清单为 `CHECKSUMS.sha256`。升级时停用旧版智商检测，直接上传同 ID 安装包后启用，保留原有配置和记录。完整步骤与账号导入格式见 [安装与自动登录说明](docs/MERGED-PLUGIN.md)，检测设置见 [智商检测说明](docs/PLUGIN.md)。

## 目录

```text
sub2api_plugins/
├── iq-guard-0.3.2.s2plugin    唯一发布安装包
├── publisher-config.yaml    发布者公钥
├── CHECKSUMS.sha256          发布文件校验
├── cmd/、internal/、ui/      合并插件源码
├── login-worker/            内置登录执行器源码、锁定依赖和测试
├── assets/                  执行器归档与 Linux 运行依赖清单
├── third_party/             插件 SDK 与许可证
├── integration/、tools/     集成测试、打包及验证工具
├── docs/                    使用说明和当前版本验证记录
├── runtimes/                构建生成的运行文件
├── .private/                本地发布签名密钥
└── .tools/                  本地 Go 工具链、测试浏览器和依赖缓存
```

## 构建

需要 Go 1.25+、Node.js 22+、npm 和 tar。在项目根目录执行：

```powershell
# 使用项目本地 Go 工具链时先加入 PATH；已安装 Go 可跳过。
$env:PATH = "$PWD\.tools\go\bin;$env:PATH"
./build.ps1 -SigningKey ./.private/iqguard.ed25519

# 只测试、构建运行文件和执行器，不生成签名包。
./build.ps1 -BuildOnly
```

Linux/macOS 使用 `SIGNING_KEY=/path/to/iqguard.ed25519 sh build.sh`；只构建使用 `sh build.sh --build-only`。脚本从本目录读取源码，并将唯一签名包输出到本目录。发布必须沿用现有智商检测签名密钥，公钥不变。

## 验证

```powershell
go test -mod=readonly ./...
go vet -mod=readonly ./...
npm.cmd --prefix login-worker ci --omit=dev --ignore-scripts --no-audit --no-fund

# 浏览器测试可使用本地已保留的 Playwright 浏览器。
$env:PLAYWRIGHT_BROWSERS_PATH = "$PWD\.tools\browsers"
node --test login-worker/test/*.test.cjs
node tools/ui-test/smoke.cjs

# 合并进程端到端测试使用 Windows 开发程序。
go build -mod=readonly -o runtimes/windows-amd64/e2e-host.exe ./tools/e2e-host
node tools/e2e-merged.cjs
```

宿主安装器复核执行 `node tools/check-host-package.cjs`，默认使用 `tools/host-fixture/` 中保留的三份原版安装器参考文件。需要对照外部源码时，执行 `node tools/check-host-package.cjs ./iq-guard-0.3.2.s2plugin /path/to/sub2api`。当前验证记录见 [VERIFICATION-plugin-v0.3.2.md](docs/VERIFICATION-plugin-v0.3.2.md)。

本地签名密钥、依赖缓存和运行文件不属于源码交付；安装包只包含清单声明的 Linux 运行文件、界面与执行器资源。第三方来源及许可见 [THIRD_PARTY.md](THIRD_PARTY.md) 和 [LICENSE](LICENSE)。




