# 内置登录执行器

`managed.cjs` 通过标准输入接收配置，处理邮箱、密码、TOTP 和代理登录。批量导入格式见[掉线巡检说明](../docs/MERGED-PLUGIN.md#掉线巡检)。

真实凭据、`node_modules`、下载缓存和运行状态应与源码分开保管。
