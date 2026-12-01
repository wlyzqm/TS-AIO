# Third-party code

TS-AIO is GPL-3.0; see LICENSE. Source distribution retains third-party licenses.

| Component | Source | License | Local changes |
|---|---|---|---|
| TeamSpeak native client | honeybbq/teamspeak-go, pinned in third_party/teamspeak-go/UPSTREAM.md | MIT | Audio encryption, packet sequencing and response parsing |
| Domestic music providers | AynaLivePlayer/miaosic, c509534bd7bbc9c4094ec6c2663901cb67fec342 | MIT | See third_party/miaosic/UPSTREAM.md |
| Kugou gateway protocol reference | MakcRe/KuGouMusicApi 5472e8e4d99acc178fa3cbe492281cbb5ec87871 | MIT, retained in third_party/miaosic/LICENSE.KuGouMusicApi | Signed metadata gateway, audio routing and quality fallback |
| OIDC | coreos/go-oidc v3 | Apache-2.0 | Unmodified module dependency |
| SQLite | modernc.org/sqlite | BSD-3-Clause | Unmodified module dependency |
| Vue / Vite | vuejs/core / vitejs/vite | MIT | Unmodified build dependencies |

Exact Go and frontend dependencies are locked in go.mod/go.sum and web/package-lock.json. Portable preview bundles preserve dependency notices under licenses/ and exact tool URLs and hashes in tools-manifest.json. scripts/release-tools.json locks external executables; docs/portable.md records their provenance and runtime baselines. The companion source archive includes this project and its modified third-party sources.

- **yt-dlp 2026.08.19**（外部可执行工具，非 Go 链接依赖）：https://github.com/yt-dlp/yt-dlp 。源码采用 Unlicense，官方可执行文件还包含第三方组件，分发时须保留对应发布包的许可；本机使用官方 Linux amd64 文件及官方 SHA-256 清单校验。EJS 来源 https://github.com/yt-dlp/ejs ，运行时从工具目录/PATH 查找，未将其源码复制入本项目。预览打包脚本同时保留官方 LICENSE 与 THIRD_PARTY_LICENSES.txt，以及 Node.js 完整许可；FFmpeg 保留该构建所附许可。

- **Spotify 匿名元数据研究**：参考 [SpotAPI](https://github.com/Aran404/SpotAPI) GPL-3.0 的公开客户端认证与分页流程，以及 [SpotipyFree](https://github.com/TzurSoffer/spotipyFree) MIT 封装；Go 实现未新增其 Python 依赖。匿名客户端验证参数使用其公开上游 [ThetaDev/spotify-secrets](https://code.thetadev.de/ThetaDev/spotify-secrets)。实际查询定义由 Spotify 当前公开网页资源提取。使用的公开接口字段、运行证据和限制见 `docs/foreign-sources.md`。

- B站会话与 WBI 协议对照 [yt-dlp Bilibili 提取器](https://github.com/yt-dlp/yt-dlp/blob/master/yt_dlp/extractor/bilibili.py)。二维码使用现有 `github.com/makiuchi-d/gozxing` 的编码器，无新增依赖。实现与验证范围见 [本轮更新](docs/2026-09-11-ux-accounts.md)。
