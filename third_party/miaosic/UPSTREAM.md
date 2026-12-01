# Local changes

Source: https://github.com/AynaLivePlayer/miaosic at c509534bd7bbc9c4094ec6c2663901cb67fec342 (2026-05-21 16:02:24 UTC). MIT license retained. Root API, utils, and the Kuwo/QQ/Kugou providers are included; CLI and unused providers are excluded. Root go.mod uses v0.0.0 with a local replacement; the commit above is the source pin.

Changes for TS-AIO: request cancellation and bounded responses; playlist completeness and progress checks. Upstream live tests are retained for reference and are not part of root offline test execution. See tsaio_test.go files for local regressions.

- Kuwo 歌词改用当前 www/openapi 接口，直接保存秒时间戳；搜索补全 DURATION 并避免为空封面生成无效 URL。三个国内平台歌单最大 10,000 首，超出明确失败。

- 2026-09-09 国内播放修正：QQ 使用标准文件名与 `purl`，批量请求目标音质及 MP3 128 kbps 后备，保留实际账号 UIN；不再将 `wifiurl` 视为可下载地址。参数对照 guohuiyuan/music-lib `3b22e851f4fa2f55ceab943fa846a71536fed4f9` 的公开协议用法，未引入其依赖。
- 酷狗歌曲详情改为带签名的 HTTPS 网关，保存毫秒时长；V5 音源对齐秒时间戳、trackercdn 路由、当前客户端参数和明确关闭试听的字段，并在音质不可用时尝试 128 kbps。协议参考 MakcRe/KuGouMusicApi `5472e8e4d99acc178fa3cbe492281cbb5ec87871`，MIT 许可保留在 `LICENSE.KuGouMusicApi`。标准版匿名免费歌曲实际验证；不将受限曲目返回无 URL 推断为所有歌曲必须登录。
- 酷我单曲详情补全 `duration` 秒字段到 DurationMS，避免已知时长只在搜索结果出现。详情/音源回归见各 provider 的 `tsaio_*test.go`；不会在普通测试中使用真实账号。

- 2026-09-11 平台扫码接入：酷狗扫码生成与查询使用 HTTPS，确认前校验 token/userid。账号存储和授权路由由 TS-AIO 负责。

- 2026-09-11 清理：移除无调用的 Kugou.cookieString、qqSignMap 及微信二维码旧注释实现。酷狗搜索已使用动态关键词与分页；超出当前播放需求的音质/API 迁移不作为实现待办保留。

- 2026-10-20：移除网易云 provider 与 Music163Api-Go 依赖；TS-AIO 的根 GPL-3.0 许可保持不变。

2026-10-20：为 QQ、酷狗和酷我注入独立 HTTP Transport，为酷我原始 TCP 注入 DialContext；QQ 设备初始化沿用请求上下文；QQ 搜索歌曲类型改为接口要求的数字 0。改动用于国内 SSH 出口，不修改进程全局代理。

2026-10-20：QQ 设备初始化超时或返回空设备标识时，保留已有 QIMEI，或把 SDK 原有备用值写回设备。修正备用值仅返回但调用方忽略、导致后续请求始终携带空 QIMEI 并返回空搜索结果的问题；未增加请求重试。
