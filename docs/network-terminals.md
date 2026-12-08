# 网络插卡终端

可以在一套 sky-card 后台中选择插卡终端，远程扫描、添加和管理对应终端的设备。现有单机启动命令可直接使用。启用网络终端时，中心通过设备管理页的终端选项区分本机和远端，远端设备 ID 由终端 ID 和本机设备 ID 组合生成。

## 主机（后台和插卡）

主机使用现有的配置和数据目录，正常管理本机 USB 模组。打开终端接入后，设备管理中的「主机插卡」显示本机设备，其他选项显示对应终端的设备和独立配额。网页和 App 继续使用同一个主机入口。

给每个终端生成一个独立的随机令牌，把令牌保存在终端的配置目录，权限设为 `0600`。使用 `openssl rand -hex 32` 可生成令牌。计算令牌文本的 SHA-256 时去掉末尾换行，中心注册表只放哈希。

```json
[
  {
    "id": "rack-a",
    "name": "插卡终端 A",
    "token_sha256": "<64 位十六进制哈希>"
  },
  {
    "id": "rack-b",
    "name": "插卡终端 B",
    "token_sha256": "<另一个终端令牌的哈希>"
  }
]
```

```sh
./hideck -c config/config.yaml -terminal-registry config/terminals.json
```

## 纯后台中心

服务器只负责管理远端插卡终端时，在中心启动参数中加入 `-terminal-center-only`。
设备管理和代理管理只列出注册的终端，设备扫描、添加和设备操作在所选终端执行。

```sh
./hideck -c config/config.yaml -terminal-registry config/terminals.json -terminal-center-only
```

## 终端连接

中心通过受信 HTTPS 提供 `/api/terminal-agent/connect`，反代需要传递 WebSocket Upgrade 请求。局域网和 Tailscale 都可以作为网络传输。部署在同一开发机的隔离测试也可以在回环地址用 HTTP。

使用主机的内网 HTTPS 地址时，如果主机使用私有 CA，把该 CA 的**公开证书**放到终端上，用 `-terminal-center-ca-file config/center-ca.crt` 指定。中心地址必须匹配证书中的名称或 IP。

## 终端

每台终端在自己的工作目录使用独立配置和数据目录，USB 模组接到该终端。终端程序主动连接中心。

```sh
./hideck -c config/config.yaml \
  -terminal-id rack-a \
  -terminal-center https://sky-card.example.com \
  -terminal-token-file config/terminal.token
```

中心管理员进入「设备管理」，先选对应终端，再扫描添加设备。连接中断时，中心显示终端离线，终端后台重连。操作超时后可先刷新设备状态确认结果。

## 本阶段范围

本阶段接入设备列表、扫描和添加、配置、刷新、重启、AT 与 USSD、VoWiFi 连接控制、已安装 eSIM 档案管理。远端号码的呼入呼出、短信和业务记录汇总，以及远端的 eSIM 下载和 E911 页面，留待后续接线和实机验证。
