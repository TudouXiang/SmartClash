# SmartClash

把多份订阅里的节点放进同一组。直连失败时，先在组内挑选可用线路，再按顺序尝试备用组。

[快速开始](#快速开始) · [节点分组](#节点分组) · [延迟与选线](#延迟与选线) · [线路诊断](#线路诊断) · [运行与配置](#运行与配置) · [从源码构建](#从源码构建)

![SmartClash Web 节点组，左侧按优先级排列，右侧按中位延迟排序](docs/images/smartclash.png)

*Web 版演示数据。日本与韩国组的 8 个节点中有 7 个达标，当前首选东京 01。*

## 快速开始

SmartClash 可以独立运行。Windows 提供 Rust 原生客户端和 Web 版，Linux 可运行 [Web 后台](#linux-web-后台)。还没有可执行程序时，请先[从源码构建](#从源码构建)。

1. **打开应用。** 在 Windows 解压构建包后，运行 `SmartClash.exe`。只用浏览器时，运行 `SmartClash-Web.exe` 并打开 [本机管理页](http://127.0.0.1:17930/)。还没有订阅时，可在 Web 版先点「预演线路切换」试试阈值，演示不会发出网络请求。
2. **准备内核。** 代理和测速需要兼容的 Mihomo。把 `mihomo.exe` 或 `mihomo` 放在 Web 服务程序旁，或将 `SMARTCLASH_MIHOMO` 设为可执行文件的绝对路径，再重启程序。构建包不含内核和订阅。
3. **导入线路。** 在 Web 的「机场订阅」或桌面端的「管理订阅」中，每行粘贴一条公网 HTTPS 订阅地址，单次最多 8 条。也可导入本地 Clash YAML、节点链接或 Base64 内容。核对节点名称、地区、增减数量和空组提示，确认后保存。
4. **测速并启用。** 在「节点组」选择「全部线路」，点「组内测速」，再打开右上角的代理开关。将应用的 HTTP 或 SOCKS5 代理设为 `127.0.0.1:17890`。如果改过端口，以页面显示的地址为准。

> `17930` 是管理页端口，`17890` 是默认代理端口。SmartClash 启动时不会接管系统代理。需要保留域名时，请选择支持远端解析的 SOCKS5 客户端。避免把代理入口指向自身，退出前先停用应用中的代理。

## 节点分组

例如，想混用两份订阅里的日本和美国节点，同时把凤凰城留作备用，可以这样设置。

| 顺序 | 组名 | 收录方式 | 延迟上限示例 |
| --- | --- | --- | --- |
| 1 | 日美混合 | 「地区或城市」选日本和美国，单独排除凤凰城节点 | 180 ms |
| 2 | 凤凰城备用 | 只选凤凰城 | 300 ms |
| 3 | 全部线路 | 保留首次导入时建立的组，移到最后 | 350 ms |

来源留空时，自动收录所有已启用订阅中的匹配节点。也可以逐个勾选或排除节点，关闭自动收录即可固定当前成员。每组可选综合优选、稳定优先、最低延迟、固定顺序或节省流量。

默认连续 **2 轮** 超限或失败才暂停该节点，连续 **2 轮** 达标后恢复。未测速的节点也可以尝试。首选组没有可用节点时才轮到下一组，每组按自己的上限判断。临时优先和站点记忆都遵守组顺序。

## 延迟与选线

**列表显示最近一次测速，按「中位延迟」排序时看最近最多 5 次成功结果的中位数。** 例如最近 5 次是 `52、48、54、50、380 ms`，列表显示 `380 ms`，排序用 `52 ms`。在 Web 版点节点名称可查看测速目标、中位数和成功次数。桌面端把鼠标移到延迟值上可查看统计。点击延迟值可单独复测。

每次测速通过指定节点新建连接，向选定地址发出一次 HTTPS `HEAD` 请求。计时从开始建连到收到响应头，包含 TLS 握手，最多等 5 秒。设置中的直连超时只影响业务连接回退。比较不同客户端时，先对齐测速网址、连接方式和统计口径。

<details>
<summary>测速地址、成功条件和错误提示</summary>

| 目标 | 地址 | 成功条件 |
| --- | --- | --- |
| Cloudflare（默认） | `https://cp.cloudflare.com/generate_204` | HTTP 204 |
| Google | `https://www.gstatic.com/generate_204` | HTTP 204 |
| Microsoft | `https://www.msftconnecttest.com/connecttest.txt` | HTTP 200，且响应类型非 HTML |
| GitHub | `https://api.github.com/` | HTTP 200，且响应类型非 HTML |

测速不跟随跳转。响应不符合预期时显示 HTTP 状态码。超时、DNS、TLS、连接和内核错误分别显示。若代理只报告断连，无法判断远端 DNS 的状态，界面会显示连接失败。测速只反映到所选地址的请求耗时，带宽、其他网站和账号权限需单独验证。

</details>

<details>
<summary>自动测速、历史窗口和综合优选</summary>

- 启用代理后，后台默认每 60 秒检查一次，每轮最多测 16 个节点，4 路并发。优先检查活跃候选，其余节点轮测。
- 每个节点按测速目标分别在内存中保留最近 12 次结果。距上次测速超过 6 个检查间隔且超过 180 秒时，记录失效。服务重启会清空记录。手动暂避对所有目标生效。
- 综合优选对同等健康状态的节点按分值从低到高排序。基础分为 `延迟中位数 + 绝对偏差中位数 + 600 × 近期失败次数 / 样本数`。前两项使用最近最多 5 次成功结果，少于 3 次时偏差计为 0。连续超限和恢复看每轮实际结果。

</details>

## 线路诊断

在 Web 版的「线路诊断」输入域名、端口和协议，点「预演」即可查看匹配的策略和候选顺序。预演不访问目标，实际连接还受 DNS 和直连状态影响。下方的「最近记录」列出各次连接尝试的来源、协议、端口、时间与耗时。耗时从本次建连开始，计至收到首个响应或失败。一次访问可能包含多次尝试，耗时与节点测速的结果可能不同。

通过普通混合端口发起的连接显示「本机」。启用 [Orbit 的 Tailscale 出口中继](https://github.com/TudouXiang/Orbit/tree/main/deploy/lubancat/exit) 后，转发连接显示「Tailscale · 设备名」。暂时无法匹配设备时会显示「Tailscale · 未识别设备」。可在网页和桌面端按设备、站点、协议、端口或节点搜索。日志只保留在内存中，重启后清空，分享截图前请留意设备名和访问目标。

<details>
<summary>查看 github.com 的选线预演和最近记录（演示数据）</summary>

![SmartClash 线路诊断，预演先直连 github.com，失败后依次尝试日本与韩国组的节点](docs/images/diagnostics.png)

</details>

- **直连优先** 使用当前机器的网络路径，已有 VPN、TUN 或系统路由可能影响结果。直连失败且代理成功后，按目标、端口和协议分别记忆，默认保留 5 分钟。到期后下一次新连接重试直连。
- **公网仅代理** 让公网连接使用代理。**仅直连** 可在没有内核时工作。SSH 的 22 端口、本地网络和 Tailscale 等管理目标保留直连。
- **业务策略** 可为域名和子域名指定有序的代理候选组，最长匹配后缀优先。策略只限定代理候选。单次连接最多尝试 12 个节点，并受总超时约束。

<details>
<summary>协议边界与连接中断</summary>

SmartClash 不更改系统 TUN 或 DNS。已提交的 HTTP 请求不会自动重发。TLS 只在可安全重试的握手早期尝试切换。SOCKS5 UDP 对可识别的 DNS 和 QUIC 超时通过后续会话重试。部分 UDP 应用本来就没有应答，无法仅凭这一点判定故障。

已建立的连接不会迁移。更换内核配置、关闭代理或切换后台进程可能中断当前连接。

</details>

## 运行与配置

<details>
<summary>Windows 快捷键、托盘和系统代理</summary>

桌面界面使用 Rust 和 egui。`Ctrl+I` 导入订阅，`Ctrl+S` 保存偏好。关闭窗口会释放渲染器并保留托盘，再次启动会显示已有窗口。加 `--tray` 可直接启动到托盘。

右键托盘可启停代理、测速、导入订阅、查看连接记录或打开偏好设置。开启系统代理前，先在页面启动本机代理。系统代理只影响支持该设置的软件。退出托盘时，客户端会尝试恢复接管前的设置。

桌面和 Web 均可逐行修正批量预览中出错的链接，或只导入可用项。展开「查看节点名称」可核对结果。桌面首次启动时，可加 `--preview-stdin` 从标准输入读取 UTF-8 内容，确认后才保存。

</details>

<details>
<summary>桌面、Web 与 Orbit 如何共享状态</summary>

同一台 Windows 电脑上，同一用户使用默认配置时，[Orbit 插件](https://github.com/TudouXiang/Orbit/blob/main/docs/smartclash.md)、桌面和 Web 共用一个代理后台，任意入口均可修改设置。数据默认保存在 `%APPDATA%\SmartClash`。若原先只有 Orbit 插件保存了订阅，会沿用原目录。不同机器各自保存配置。

先启动独立 Web 时，退出桌面不会停止它。先启动桌面时，退出托盘也会结束它启动的后台。如果还有其他服务进程运行，首个后台进程退出后由另一进程接手。未确认的预览可能需要重新导入。

| 环境变量 | 用途 |
| --- | --- |
| `SMARTCLASH_HOME` | 独立版数据目录，Web 也可用 `-data` |
| `ORBIT_SMARTCLASH_HOME` | Orbit 使用自定义配置时，指向同一数据目录 |
| `SMARTCLASH_PORT` | 管理页端口，Web 也可用 `-port` |
| `SMARTCLASH_MIHOMO` | Mihomo 可执行文件的绝对路径 |

SmartClash 使用独立的 Mihomo 进程、回环地址随机端口和独立鉴权。现有 Mihomo 或 Clash Verge 的配置保持不变。

</details>

<details>
<summary>订阅更新、凭据与恢复</summary>

- 只提取支持的节点，忽略订阅里的脚本、路由和 DNS 配置。系统返回 Fake-IP 或遇到解析、连接失败时，程序会尝试使用阿里公共 DNS 或 Cloudflare 加密解析订阅域名。解析器只接收域名，下载仍验证 HTTPS 证书。
- 可开启远程订阅自动更新，每份订阅至少间隔 6 小时。更新失败、节点减少超过四分之一，或原先有成员的组变空时，保留旧配置。节点未变时只更新额度和时间。
- 订阅与节点凭据以本地 JSON 保存。请限制数据目录访问权限，勿上传或分享。手动修改后可恢复上一份配置，移除订阅会清理旧备份。清空最近记录也会清除站点记忆和回退缓存。

</details>

## 从源码构建

在终端获取源码，接着选择对应平台的构建方式。

```sh
git clone https://github.com/TudouXiang/SmartClash.git
cd SmartClash
```

### Windows x64

需要 Go 1.26.1 或以上、Rust stable MSVC、Visual Studio C++ Build Tools 和 Windows SDK。打包测试还需要 Python 3.10 或以上和 Windows 图形桌面。

```powershell
.\build.ps1 -Test -Zip
```

脚本优先使用项目内的 `.toolchain`，也可使用 `PATH` 中的 Rust。`-Core` 启用 Mihomo 隔离出口测试，`-Offline` 只使用缓存依赖，`-OutputPath` 指定输出目录。

默认输出在 `dist/`。`SmartClash-win-x64.zip` 包含桌面端和 Web 后台，`SmartClash-Web-win-x64.zip` 仅含 Web 后台，校验值见 `SHA256SUMS`。只构建 Web 版可运行 `go build -trimpath -o dist/SmartClash-Web.exe .`。

### Linux Web 后台

安装 Go 1.26.1 或以上后，在仓库根目录运行以下命令，然后访问 [本机管理页](http://127.0.0.1:17930/)。原生桌面和托盘目前仅支持 Windows。

```sh
go build -mod=readonly -trimpath -o SmartClash-Web .
go test -mod=readonly -count=1 ./...
./SmartClash-Web
```

### 代码与测试

[smartclash/](smartclash/) 实现分组、网关、订阅、内核控制和主进程接管。[native/](native/) 是 Rust 客户端，[web/](web/) 是浏览器界面。独立构建无需 Orbit 源码或进程。

[tests/packaged.py](tests/packaged.py) 检查分发程序、唤醒和关闭行为。安装 Python、Playwright 和 Chrome 后，可运行 `python -B tests/latency_ui.py` 离线验证测速状态、异常详情、中位延迟排序和窄屏布局。
