# cc-agent 的 Go 骨架实测（2026-12-08）

用来支撑语言选型（cc-agent 用 Go）的实测，不是产品代码。

`main.go` 是一个最小骨架：TLS 1.3、必须出示客户端证书的 HTTPS 服务（两个接口），纯 Go 的 SQLite（modernc.org/sqlite v1.64.0），引入 go-proxmox v0.12.0（只建了客户端，没有调用），每 0.2 秒执行一次 `cat /proc/loadavg` 并写一条记录，模拟巡检。

环境：沙箱，ARM 的 Linux；Go 1.27.4（从 go.dev 下载，核对了 sha256）；模块经 goproxy.cn 下载。编译参数 `CGO_ENABLED=0 -trimpath -ldflags="-s -w"`。证书用 openssl 现签的 P-256 私有 CA。

结果：

- Linux x86 版 12,198,048 字节，静态链接；Linux ARM 版 11,534,496 字节；macOS ARM 版 11,550,418 字节。只有 TLS 服务、不带 go-proxmox 和 SQLite 的对照程序 6,279,328 字节。
- 编译 Linux x86 版用时 17 秒（首次，含依赖编译）。
- 内存（ARM 版运行时读 /proc 的 VmRSS）：启动 2 秒 10.4 MB；10 秒后 11.0 MB；连续 300 个请求（每个都新建 TLS 连接，返回 200 条记录）后 17.9 MB；再并发 400 个请求后 19.0 MB；静置 30 秒后 19.5 MB。
- 300 个顺序请求共 2.8 秒，主要是每次新建 TLS 连接的开销。
- 不带客户端证书的 curl 请求失败（curl 返回 56），没有进入任何接口。

x86 版的内存没有实测，Go 程序在两种架构上的内存占用一般接近。
