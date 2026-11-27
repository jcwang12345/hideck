# HiDeck 后端服务与手机 App 改造方案

## 目标和交付范围

后端继续部署在开发机 `sim-dev`（`100.64.0.47`），沿用现有 Go 服务、用户、授权关系、号码池、通话记录和短信数据。普通用户在手机 App 登录并使用现有业务，管理员继续通过 Web 管理设备、SIM/eSIM、号码池和代理。开发、联调和验收环境统一使用 `sim-dev`。

建议 App 使用 **Flutter + `flutter_webrtc`**。以 Android 手机作为首台语音联调设备，通过后再在 iPhone 上验证，最终交付 Android 和 iOS 两个安装包。两端共用页面和业务流程，麦克风、扬声器、蓝牙和系统级来电按平台单独集成。[Flutter WebRTC](https://pub.dev/packages/flutter_webrtc) · [Flutter 平台集成](https://docs.flutter.dev/platform-integration/platform-channels)

## 普通用户功能对照

底部导航为「通话记录」「拨号」「短信」「我的」。拨号盘从底部直接进入，账号、语言、主题和退出登录入口放在「我的」。

| 功能 | App 交付内容 |
| --- | --- |
| 登录与账号 | 使用现有账号，沿用首次登录改密流程，支持退出、会话到期提示以及现有语言和主题选项。 |
| 拨号和接听 | 数字键盘、国际号、号码归属地、联系人选号、仅听和双向通话、前台接听与拒接、静音、挂断、DTMF、保持与恢复，以及现有通话接管能力。外呼由后端自动选线，拨号页只展示线路是否可用和呼叫进度。 |
| 通话记录和联系人 | 展示本人有权查看的记录、方向、时间、时长和结果。沿用回拨、录音播放、记录管理、联系人分组及导入导出等现有操作。 |
| 短信 | 会话列表、未读提醒、已读状态、历史分页、新建、回复、删除和发送状态。按现有短信页面保留已授权号码池及可选发送号码。线路和当前 SIM Profile 由后端核验。 |

**拨号和短信的规则分别沿用现有设计。** 普通用户拨号时只输入被叫号码。现版普通用户发送短信时可以选择已授权的号码池，也可以在池内交给后端选择线路。多账号的通话、录音、联系人和短信继续按服务端授权范围隔离。

## 系统架构

```mermaid
flowchart LR
    APP[手机 App] -->|HTTPS API · SSE| FRP[开发机现有公网入口]
    APP <-->|WebRTC 加密音频| FRP
    FRP --> HD[sim-dev 上的 Go 后端]
    WEB[管理员 Web] --> HD
    HD --> DB[现有用户、号码池与业务数据库]
    HD --> IMS[模组、SIM 和运营商 IMS]
```

- **业务和媒体分别验证。** 现有联调入口为 `https://hd.frp.suilongkeji.com:4390/`。HTTPS、API 和事件流经 `4390/TCP` 转发至开发机 `2200/TCP`。WebRTC 媒体使用 `82.157.25.77:4390/UDP` 转发至开发机 `2200/UDP`。首次联调采集手机实际选中的 ICE 候选和双向 RTP 计数。
- **电话还是由开发机上的 SIM 呼出。** App 在本机协商 WebRTC，Go 后端继续处理 SIP、IMS、ePDG、录音、线路租约和出站限流。首个技术验证项是两端原生 WebRTC 能用现有的 SDP 交换方式协商 `PCMU`，接通后分别验证上行和下行。
- **先验收现有 FRP 路径。** 在家庭 Wi-Fi、手机流量和外部 Wi-Fi 分别验证。如果受限网络上直连 UDP 不稳定，再引入 TURN 中继并验收 TCP/TLS 路径，使用短时凭据。

## API 与会话改造

先用现有 API 完成真机通话验证，再为 App 发布 `/api/mobile/v1` 稳定契约。移动接口复用现有业务实现和权限校验，输出供 App 使用的会话、通话和短信字段。该层同时负责外部错误码、版本兼容和写操作去重。

| 能力 | 现有基础 | App 接口交付 |
| --- | --- | --- |
| 身份 | `/api/auth/login`、`/api/auth/me`、`/api/auth/logout` | 沿用账号会话和撤销规则。iOS 使用 Keychain，Android 使用由 Keystore 密钥保护的存储。 |
| 调度与通话 | `/api/phone/media`、`/api/phone/call-requests`、`/api/phone/calls/*` | 普通用户提交被叫号码和媒体会话，沿用 `X-Phone-Lease` 控制通话和接管。拨号返回已受理、活动状态和最终结果，后台线路元数据由服务端管理。 |
| 状态恢复 | `/api/phone/events`、`/api/sms/events`、活动通话和历史接口 | 前台接收 SSE。重连时按事件游标补齐，再以当前活动通话和短信状态校准。切换通话、接听、挂断等按钮以服务端状态为准。 |
| 历史、短信与录音 | `/api/call-records`、`/api/phone/history`、`/api/sms/*`、录音接口 | 延续已有的记录归属、短信线路授权和录音鉴权。录音使用鉴权请求播放。短信分别显示已提交、已送达和发送失败。 |

对拨号和发短信增加由 App 生成的请求幂等键，按账号和操作去重。切网或 HTTP 超时时，App 用原键查询处理结果，避免首个响应丢失后再次外呼或发短信。后端统一检查账号停用、线路授权、通话所有权和录音权限。客户端日志用请求编号和错误码关联服务端，保持登录令牌、媒体租约和短信正文私密。[Apple Keychain](https://developer.apple.com/documentation/security/keychain-services) · [Android Keystore](https://developer.android.com/privacy-and-security/keystore)

## 来电与手机系统集成

首版实现 **App 前台来电**，交付来电响铃、接听、拒接和通话中音频切换，并测试已接通通话在锁屏、解锁、蓝牙切换和系统电话打断后的表现。仅听呼叫只建立下行媒体。双向通话在发起或接听时向系统申请麦克风权限。

**后台来电和系统接听界面作为第二阶段。** iOS 接入 PushKit 和 CallKit，Android 接入推送和 Core-Telecom。服务端增加设备推送绑定、事件有效期及去重，手机收到通知后还要查询通话状态，让多个客户端对同一来电只有一次有效接听。面向无 Google 服务的 Android 手机时，单独选择厂商推送和验收机型。[Apple PushKit](https://developer.apple.com/documentation/pushkit/responding-to-voip-notifications-from-pushkit) · [Android Core-Telecom](https://developer.android.com/develop/connectivity/telecom/voip-app/telecom) · [FCM 客户端条件](https://firebase.google.com/docs/cloud-messaging/android/get-started)

## 实施任务与验收

| 顺序 | 修改任务 | 验收交付 |
| --- | --- | --- |
| 1. 真机打通链路 | 先用普通用户账号在 Android 真机上验证登录、ICE 协商、后台自动选线、仅听和双向呼叫，通过后在 iPhone 上复验。记录日志中的请求编号、SIP 结果和媒体状态。 | 同一线路在家庭 Wi-Fi、手机流量和一处外部 Wi-Fi 完成外呼。使用受控测试号码真人接听，验证双方实际听到声音。响铃或进入语音信箱单独记录。 |
| 2. 首版功能交付 | 实现移动契约、请求幂等、三个业务页面、录音鉴权与播放、短信未读和回执、联系人及账号流程。保留管理员 Web 的入口。 | 两个普通用户互测数据隔离。验证外呼自动分配、授权 SMS 线路、收到短信、录音播放、断网重连、多端接管、重复点击和自动选线失败提示。 |
| 3. 开发机部署及分发 | 备份开发机二进制、配置和数据库后部署。完成 iOS 签名与 TestFlight 内测、Android 签名 APK 内测，整理版本号、安装入口及回滚步骤。 | iPhone 和 Android 真机能安装、登录并通过上述用例。通过 App 测试、后端权限测试和现有 Web 回归后交付安装包。 |
| 4. 后台来电 | 接入推送与系统来电，处理多设备抢接、来电已结束、通知权限关闭和厂商推送差异。 | 分别验证前台、后台和锁屏状态，包括来电提醒、接听、取消、错过来电以及已有通话时的系统行为。 |

首版分发需要具备 App Store Connect 权限的 Apple 开发者团队，以及 Android 内测签名。后台来电阶段使用单独的推送授权与真机验收。如果锁屏收到新来电是首发必需能力，将第 4 项并入首版发布门槛。[Apple TestFlight](https://developer.apple.com/testflight/) · [Android 签名与构建](https://docs.flutter.dev/deployment/android)

## 当前代码与部署依据

- 普通用户实际导航和页面见 [AuthenticatedShell.vue](../web/src/layouts/AuthenticatedShell.vue)、[Phone.vue](../web/src/views/Phone.vue) 和 [Sms.vue](../web/src/views/Sms.vue)。
- 权限和业务入口见 [member_access.go](../internal/api/member_access.go)、[phone_dispatch.go](../internal/api/phone_dispatch.go)、[sms_access.go](../internal/api/sms_access.go) 及 [OpenAPI](../internal/api/openapi.hideck.yaml)。
- HTTPS、FRP 端口映射和 ICE 候选配置见 [HTTPS 与 WebRTC 部署指南](https-webrtc.md)。
