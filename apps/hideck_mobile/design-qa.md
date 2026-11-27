# HiDeck 安卓界面复检

final result: passed

## v0.1.11 短信列表、会话和发送

以最后一张三屏设计稿为基准，在 390 × 844 逻辑像素下分别捕获短信列表、会话和新建短信。对照图两侧等宽显示，保留原高宽比。实装沿用 App 的底部导航及 Material 图标，草稿为空时发送按钮显示禁用态。

| 界面 | 实装对照 |
| --- | --- |
| 短信列表，号码筛选与未读标记 | [列表](/Volumes/Data/esim/runtime/sky-card-sms/inbox-comparison.png) |
| 短信会话，回复结果待确认 | [会话](/Volumes/Data/esim/runtime/sky-card-sms/thread-comparison.png) |
| 新建短信，选择发件号码并填写正文 | [新建](/Volumes/Data/esim/runtime/sky-card-sms/compose-comparison.png) |

在图稿复检中调整了标题区和列表行的间距，提高正文与主要操作的字号，并修正按钮的中文字体继承。18 项 Flutter 测试通过，覆盖 320 × 640 窄屏、联系人与已授权发件号码选择、会话内回复、已读回执、禁发时段保留草稿，以及连接不确定时只请求一次。现有后端接口的针对性测试通过，运营商实际送达待真机验证。

## v0.1.9 通话记录

[确认的设计稿](/Users/macos/.codex/generated_images/01a1b151-6ba1-7c71-a0fe-9fcc34504172/exec-bd8ba2fa-c344-4f9d-8d1d-8517f30b9217.png) · [实装截图](/Users/macos/.codex/visualizations/2026/11/06/01a1b151-6ba1-7c71-a0fe-9fcc34504172/hideck-android-0.1.9/history-implementation.png) · [全屏对照](/Users/macos/.codex/visualizations/2026/11/06/01a1b151-6ba1-7c71-a0fe-9fcc34504172/hideck-android-0.1.9/history-comparison.png) · [录音局部对照](/Users/macos/.codex/visualizations/2026/11/06/01a1b151-6ba1-7c71-a0fe-9fcc34504172/hideck-android-0.1.9/history-recording-comparison.png)

设计稿为 853 × 1844 px。Flutter 以 390 × 844 逻辑像素和 2.0 像素密度渲染，截图为 780 × 1688 px。两侧统一缩放为 390 × 844 px 对照。对照使用相同的五条记录，第一条录音播放到 12 秒，第四条保留播放按钮。另捕获了[录音收起状态](/Users/macos/.codex/visualizations/2026/11/06/01a1b151-6ba1-7c71-a0fe-9fcc34504172/hideck-android-0.1.9/history-collapsed.png)。列表层级、日期、号码、状态、色彩和导航均通过复检。播放图标和分隔线与设计稿有轻微差异，实装采用 Flutter Material 控件。

13 项 Flutter 测试和一项视觉捕获测试通过。使用模拟 API 和媒体通道验证了本地日期分组、320 × 640 窄屏、录音加载与释放、通话详情和录音鉴权。电话本与填入拨号盘继续使用既有业务入口。

安卓模拟器已完成 v0.1.8 到 v0.1.9 的覆盖安装。sim-dev 更新接口返回 v0.1.9，下载接口的文件大小、校验标识和文件前缀已与本地发布包核对。

## v0.1.8 拨号与通话设计对照

| 界面和状态 | 设计稿 | Flutter 实装 | 对照图（左为设计稿，右为实装） |
| --- | --- | --- | --- |
| 拨号，已选主叫并输入国际号码 | [拨号设计](/Users/macos/.codex/generated_images/01a1b151-6ba1-7c71-a0fe-9fcc34504172/exec-fd824dc9-d08d-47a9-bf53-50c2ea24f224.png) | [拨号实装](/Users/macos/.codex/visualizations/2026/11/06/01a1b151-6ba1-7c71-a0fe-9fcc34504172/hideck-android-0.1.8/dial-implementation.png) | [全屏](/Users/macos/.codex/visualizations/2026/11/06/01a1b151-6ba1-7c71-a0fe-9fcc34504172/hideck-android-0.1.8/dial-comparison.png) · [主叫选择与号码输入](/Users/macos/.codex/visualizations/2026/11/06/01a1b151-6ba1-7c71-a0fe-9fcc34504172/hideck-android-0.1.8/dial-controls.png) |
| 通话，外呼等待接听 | [通话设计](/Users/macos/.codex/generated_images/01a1b151-6ba1-7c71-a0fe-9fcc34504172/exec-bb54172d-1acd-44df-be54-15104ea11ade.png) | [通话实装](/Users/macos/.codex/visualizations/2026/11/06/01a1b151-6ba1-7c71-a0fe-9fcc34504172/hideck-android-0.1.8/calling-implementation.png) | [全屏](/Users/macos/.codex/visualizations/2026/11/06/01a1b151-6ba1-7c71-a0fe-9fcc34504172/hideck-android-0.1.8/calling-comparison.png) · [通话控制](/Users/macos/.codex/visualizations/2026/11/06/01a1b151-6ba1-7c71-a0fe-9fcc34504172/hideck-android-0.1.8/calling-controls.png) |

两张浅色设计稿均为 852 × 1846 px。Flutter 实装采用 390 × 844 逻辑像素和 2.0 像素密度，捕获尺寸均为 780 × 1688 px。对照时将两侧等比缩放为约 390 × 844 px，比较 App 内的布局、字号、留白、色彩、标准图标和中文标签。测试使用 Flutter 页面实装与模拟 API、媒体层。

## 发现与处理

- P2 拨号。初版标题的中文字符缺失，键盘位置偏上，呼出按钮上方留白过大。修正字体回退、号码区间距和呼出区定位后，在拨号全屏图复检通过。
- P2 通话。初版控制键偏小且位置偏低。按设计调整圆形控件、控制组位置和间距，在全屏及局部对照图复检通过。360 × 640 逻辑像素的回归测试还发现接通状态可能超出首屏，已改用紧凑布局并复测。
- P3 图标笔触及底部导航采用 App 的 Material 组件，和设计稿存在轻微差异。

## 交互验证

- 多号码用户可选主叫，实际拨号请求使用选中的号码。唯一外呼按钮在拨号时请求麦克风。
- 等待接听时可看到静音、扬声器、键盘及挂断。接通前 DTMF 键盘禁用，接通后启用。接通前后控制按钮位置保持一致。
- 13 项 Flutter 测试通过，包含本次视觉捕获测试。运营商语音与实体手机系统的安装提示未在本次界面测试中验证。
- 安卓模拟器已完成 v0.1.7 到 v0.1.8 的覆盖安装，启动后确认 HiDeck 处于前台。两版 APK 的签名证书指纹一致。
