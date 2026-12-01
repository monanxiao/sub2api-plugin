# Alpine v3.21 运行环境

运行时依赖清单记录 Alpine 官方仓库中各 APK 的锁定版本。`runtime-amd64.json` 和 `runtime-arm64.json` 都锁定了 Node.js `22.23.5-r0` 和 Chromium `136.0.7103.113-r0`。

| 架构 | APK 数 | 下载字节 | 解包文件字节 | 静态解析的 ELF 数 |
| --- | ---: | ---: | ---: | ---: |
| `x86_64` | 185 | 301,869,774 | 815,362,434 | 162 |
| `aarch64` | 184 | 286,056,434 | 741,472,096 | 159 |

`lock.cjs` 验证 `APKINDEX` 和 APK 控制成员的 Alpine RSA 签名，比较控制成员在已签名索引中的散列，并匹配 APK 数据和 `.PKGINFO` 中的 SHA-256。它把 Alpine HTTPS 下载地址和完整 APK 的 SHA-256 写入清单。`verify.go` 使用与运行时初始化相同的 Go gzip/tar 读取流程遍历缓存 APK，并验证 ELF 入口的解释器及 `DT_NEEDED` 依赖闭包。

两个架构的 `lib/ld-musl-<arch>.so.1`、`usr/bin/node` 和 `usr/lib/chromium/chromium` 都是 0755 常规 ELF。`usr/lib/chromium/chrome` 是相对链接 `chrome -> chromium`。Node 和 Chromium 的 `DT_NEEDED` 可通过私有根下的 `lib:usr/lib` 解析，不需要把 `usr/lib/chromium` 加入 `LD_LIBRARY_PATH`。Chromium 自有的图形库等仍随浏览器目录保留。Windows 已完成静态验证，Linux 非 root 实机启动待验证。

在 Alpine 3.21 上直接调用私有 Chromium ELF，令内核通过宿主兼容的 musl `PT_INTERP` 启动程序。私有依赖目录通过 `LD_LIBRARY_PATH` 传入。这样 Linux 的 `/proc/self/exe` 保持指向 Chromium，便于浏览器查找同目录资源及重新执行自身。
