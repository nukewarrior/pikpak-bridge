# EhAria2 + PikPak Bridge 下载助手

本目录提供基于 [EhAria2下载助手 v1.2](https://github.com/EhTagTranslation/UserScripts/blob/master/AriaEh/AriaEh.user.js) 的修改版用户脚本，保留原脚本将 E-Hentai / ExHentai 种子及存档链接发送到 aria2、查看 aria2 下载进度等功能，并为**种子磁链**新增发送到 [pikpak-bridge](../README.md) 的入口。

## 安装

1. 使用支持 `GM_xmlhttpRequest` 的脚本管理器（例如 Tampermonkey、Violentmonkey，或支持该 API 的 Safari Userscripts）。
2. 打开 [eharia2-pikpak-bridge.user.js](eharia2-pikpak-bridge.user.js) 的 Raw 页面并安装。
3. **禁用已安装的原版 EhAria2**，避免两个脚本同时运行导致界面重复。该修改版使用独立的脚本名称和命名空间；原版配置通常需要在此版本中重新填写。
4. 在脚本管理器菜单中打开“设置”，填写：
   - **Bridge 地址**：例如 `http://192.168.1.10:8080`；不要附加 `/api/v1/tasks`。
   - **无需填写下载目标 ID**。每次点击发送时，脚本通过 `GET /api/v1/targets` 实时读取 Bridge 中已启用的下载目标；只有一个目标就直接提交，多个目标会弹出选择框。
   - **Aria2 RPC / 密钥**：需要直接使用 aria2 下载时填写；保存目录无需在设置页填写，实际点击下载按钮时选择。只使用 PikPak Bridge 时 RPC 可以留空。
5. 在 Gallery 种子下载页点击“发送到 PikPak”；或在种子快捷弹窗点击青色的 **P** 按钮。原来的 aria2 和复制磁链按钮仍然保留。

> 已配置的 pikpak-bridge 服务需能从当前浏览器所在设备访问，且已完成首次初始化并配置至少一个下载目标。脚本只会发送**磁链**，不会把 .torrent 二进制文件传给后端。

## 工作方式

- 点击发送时，脚本会通过 `GM_xmlhttpRequest` 下载 E-Hentai / ExHentai / EHTracker 的实际 `.torrent` 文件，在本地解析 Bencode 元数据，并对完整的 `info` 字典原始字节计算 SHA-1，生成准确的 BTIH 磁链。**不再将下载 URL 中的标识误当成 BTIH**。
- 如果种子为纯 BT v2、下载失败、返回登录 HTML 或文件无法解析，会提示错误并停止，不会向 Bridge 提交错误磁链。支持直接传入带 40 位 BTIH 的现成磁链。
- 发送前调用 `GET {Bridge地址}/api/v1/targets` 获取当前可用目标。只有一个目标时自动选择并发送；多个目标时弹出名称及目录列表，**默认选中上次成功提交时用过的目标**。若没有历史记录或原目标已禁用/删除，则优先选中 Bridge 中配置的默认目标，最后回退到列表第一个目标。选项不再展示“（默认）”字样。
- 上次成功提交使用的目标 ID 由用户脚本管理器保存在本地（`GM_setValue`），**按 Bridge 服务地址分别记忆**，重新打开页面后仍有效。取消选择、提交失败或命中已有任务（HTTP 409）不会覆盖上次使用的记录。
- `POST {Bridge地址}/api/v1/tasks`，请求体为 `{"url":"magnet:?...","target":"选中的目标 ID"}`。目标 ID 无需手工记录或保存在脚本设置中。
- 种子快捷弹窗的 **✂ 剪刀按钮**使用与 Bridge 推送相同的 torrent 二进制解析和 BTIH 计算逻辑，复制真实磁链到剪贴板；失败时弹出错误，不会静默忽略。
- 种子快捷弹窗的三个绿色圆形按钮现在使用**同一 Flex 按钮组**，顺序固定为「发送到 aria2 → 复制磁链 → 发送到 PikPak Bridge」，间距统一为 **8px**。三个按钮均提供悬浮提示和辅助技术标签；左右布局及双行布局保持同样顺序，下载行为不变。
- **独立种子页面 `gallerytorrents.php`** 的右侧操作区独立调整为两行两列：上排 aria2 / PikPak 下载，下排站点原生的复制磁力链 / Information。新布局对原生表格操作列预留 248px 宽度，四个按钮固定 38px 高、两列各 112px、间距 8px，避免站点原有窄列把按钮文字挤成多行；同时保留原生提交按钮节点、名称、表单归属及点击事件；如果未识别到两个原生控件，则保持旧布局，不影响下载。此改动**不作用于画廊种子快捷弹窗**。
- HTTP **201** 显示“已提交”；HTTP **409** 携带 `existing_task_id` 时按状态处理：进行中的任务不重复提交，已完成/取消的种子提示确认后可以 `force: true` 新建下载尝试，失败任务提示重新执行。确认重下将直接发给 aria2，并允许覆盖 NAS 同名文件；没有暂存保护，下载失败时原文件可能不完整。
- 其他状态、网络异常或无法提取 BTIH 时显示失败原因。
- **PikPak Bridge 进度**：提交成功后按种子链接保存对应 Bridge 任务 ID（重复任务返回已有 ID 时也会关联），并在种子页、种子快捷弹窗、画廊详情页及列表页显示状态；页面重开后恢复关联。进行中的关联任务约每 5 秒查询一次 Bridge，PikPak 阶段显示云下载百分比，进入 Aria2 阶段后按下载文件的已完成/总大小显示百分比，等待、校验、清理、失败及完成单独标记。百分比仅指当前阶段，不能当作整个任务总进度；已终止任务停止高频轮询。原脚本的直接 Aria2 进度显示不变。
- **扩展列表状态位置**：通过分类元素和发布时间元素的语义选择器（而非子元素序号）计算实际空隙，并在其间显示紧凑 PikPak 状态；完成时仅显示简洁标记，下载中保留百分比和空间允许时的细进度条。保持站点原有子元素顺序以兼容按序号定位的样式；空间过窄时宁可隐藏，也不遮挡分类和时间。窗口缩放后重新计算位置。
- 存档直链（`hath.network/archive`）**仍只发送至原 aria2**，不走 PikPak Bridge。

### 下载确认弹窗中的文件信息

- aria2 保存位置弹窗与 PikPak Bridge 目标选择弹窗共用同一套**文件信息卡片**；展示位于下载目标/保存目录上方，不改变原来的任务提交流程。
- **种子快捷列表**：直接复用 `getTorrentList()` 已解析的当前种子名称、大小；在当前画廊详情页还可以显示页数。文件类型仅按名称扩展名推断，不能当作 torrent 内容已经校验。
- **种子独立下载页**：优先显示当前可见的链接名称；只有能从表格可靠识别大小时才显示大小，不会为弹窗额外调用远端服务。
- **存档一键下载**：画廊详情页从 `#gn` 标题和 `#gdd` 的 `Length` / `File Size` 读取信息；大小标为**画廊参考大小**，并非最终 ZIP 大小。画廊列表页分别兼容扩展、紧凑、精简及缩略图布局，从**当前条目标题节点**提取画廊名称（不依赖可能没有文字的封面链接），并在条目明确显示时提取页数；只有页面明确标注 `File Size` 时才显示参考大小。没有可靠数据的字段会隐藏。
- 缺失信息不显示，也不会填入虚构值；弹窗元数据来自页面 DOM/当前种子列表，使用 `textContent` 渲染，不执行文件名中的 HTML。
- **不会为了展示文件信息提前触发可能收费的存档生成请求。** 仍然必须先确认保存目录，之后才会获取存档链接。
- 仅保留已展示的入口行为：多个 PikPak 下载目标时弹出选择框；只有一个可用目标仍直接提交而不额外弹窗。

### aria2 种子文件推送

- 关闭「使用磁力链替代种子链接」时，脚本通过浏览器的 `GM_xmlhttpRequest` 获取种子文件内容，只在内存中暂存，并以 Base64 通过 `aria2.addTorrent` 上传；aria2 不需要访问 E-Hentai/ExHentai，也不会下载种子 URL。
- 开启该选项时，仍按原方式从种子内容计算 BTIH，并通过 `aria2.addUri` 提交磁力链。
- 为避免 aria2 默认把 RPC 上传的种子元数据写入下载目录，脚本会在首次直接上传前通过 `aria2.changeGlobalOption` 将运行时全局选项 `rpc-save-upload-metadata=false` 关闭，并用 `aria2.getGlobalOption` 验证后才提交。若无法关闭或验证失败，会停止上传，不会冒险留下 `.torrent` 文件。这个选项对当前 aria2 进程是全局生效的，也会影响其他客户端通过 `aria2.addTorrent` 上传的种子；aria2 重启后若要持续保持关闭，请在 `aria2.conf` 中加入 `rpc-save-upload-metadata=false`。
- aria2 的 `--rpc-max-request-size` 默认是 `2M`，而 Base64 会让上传请求比原种子大约增加三分之一。特别大的种子可能超过 RPC 请求上限；可按种子大小将 aria2 的 `rpc-max-request-size` 调高后重启。<https://aria2.github.io/manual/en/html/aria2c.html>

### aria2 保存目录的选择与记忆

- 所有直接 aria2 下载入口（种子下载页、种子快捷弹窗、列表/详情页一键下载存档、存档下载页）都会在提交任务前弹出「选择 aria2 保存位置」。
- **第一次需要手动填写 aria2 服务器上的保存目录**（如 `/downloads`）；不能留空。点击「取消」不会发起 aria2 提交，存档一键下载也不会请求付费存档链接。
- 目录选择窗口采用**单行输入框 + 右侧时钟图标按钮**，不再另占一行显示历史列表。直接编辑输入框，或点击时钟图标展开最近使用的目录；选择后会自动填回同一个输入框。没有历史记录时图标置灰。重新打开时默认填入**上一次成功提交到 aria2 时使用的路径**，点击空白处或按 `Esc` 可以关闭历史菜单。
- 只有 aria2 RPC 确认接受任务并返回 GID，才把该目录保存到用户脚本管理器的 `GM_setValue` 本地存储；取消或 RPC 失败不改变记录。
- 每个 aria2 RPC 地址独立保存最多 **10 条**最近使用目录，重复目录自动前移；不会上传到 PikPak Bridge。

## 网络权限和安全

新增 `@connect *`，以便用户配置局域网 IP、Tailscale 地址或自定义 HTTPS 域名；部分脚本管理器会弹出跨域权限提示。请**只安装可信的本仓库脚本**，并确认填写的是自己的桥接服务地址。

**当前 pikpak-bridge API 尚未内置鉴权。请勿直接将服务端口暴露到公网。** 可部署在可信局域网内，或通过受控的 HTTPS 入口及鉴权访问；从 HTTPS 页面调用 HTTP 局域网地址是否允许，取决于浏览器和脚本管理器的跨域策略。

## 来源和授权

- 原始作者：xioxin、SchneeHertz；原始项目：[EhTagTranslation/UserScripts](https://github.com/EhTagTranslation/UserScripts)
- 上游版本：EhAria2 v1.2；本地修改版：v1.3.23
- 衍生脚本保留原作者署名并依照 **GNU GPL v3** 分发，许可证全文见 [LICENSE](LICENSE)。此许可声明针对本目录派生的用户脚本，不改变 `pikpak-bridge` 其他独立代码的授权。
- 后续可通过脚本头部的 `@updateURL` / `@downloadURL` 从本仓库同步更新。

## 验证

`node --check userscripts/eharia2-pikpak-bridge.user.js` 和 `node --test userscripts/eharia2-pikpak-bridge.test.cjs`；GitHub Actions CI 会自动运行。
