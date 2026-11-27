# sky-card Android 联调版

Flutter 联调版连接 `https://hd.frp.suilongkeji.com:4390` 上的 `sim-dev`。用开发机的普通用户账号登录。点击拨号盘的绿色电话图标并授权麦克风，App 会建立双向通话。套餐绑定多个号码时，先选择主叫号码。已接通状态会显示当前会话的发送与接收 RTP 包数，双方实际听到声音后再记录双向语音验收通过。

底部为「通话记录」「拨号」「电话本」「短信」「我的」。通话记录支持填回拨号号码，短信页支持查看会话和历史消息。本次用例覆盖外呼、挂断、静音、切换扬声器和通话中按键。

## 构建

本次使用 Flutter 3.50.1、JDK 17、Android SDK 36 和 NDK 28.2.13676358。进入 `apps/hideck_mobile` 后运行以下命令。

```sh
flutter pub get
flutter analyze --no-pub
flutter test --no-pub
flutter build apk --release --no-pub
```

APK 位于 `build/app/outputs/flutter-apk/app-release.apk`。内测发布构建需要原有的 `.signing/debug.keystore`。该文件已忽略，后续发布沿用同一证书才能覆盖安装。安卓仍会按安装来源和 Play Protect 的规则检查通过网页分发的 APK。
