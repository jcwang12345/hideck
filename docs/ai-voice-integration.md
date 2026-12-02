# AI 语音外呼接口

企业的接入密钥由系统管理员在「自动任务 → AI 语音外呼 → 企业接入」生成。以 HTTPS 访问接口，请求头使用 `Authorization: Bearer <企业密钥>`。轮换密钥后，旧密钥立即失效。

## 提交批次

`POST /api/integrations/ai-voice/batches`

```json
{
  "external_id": "followup-2026-12-01",
  "items": [
    {
      "external_id": "customer-001",
      "phone": "+12025550120",
      "name": "示例客户",
      "condition": "",
      "scene": "follow_up",
      "consent_ref": "consent-001"
    }
  ]
}
```

- 每批 1–100 条，每条填写国际格式手机号、独立客户标识、场景和外呼授权记录编号。授权记录应可以追溯到允许自动语音外呼的授权。
- 场景支持 `appointment`（预约提醒）、`follow_up`（随访提醒）、`service`（服务提醒）。姓名和病情可选，只在本地加密保存。模型仅收到预定义场景。通用话术和机构公开信息经本地 eSpeak 合成语音。
- 首次提交成功返回 HTTP 202。同企业、同批次编号、同样内容的重试返回 HTTP 200 及 `existing: true`。同一编号的内容变化返回 HTTP 409。
- 管理员试听、排除不合格条目并批准批次后，系统按配置时段和号码池开始拨打。批次最多并发两通。忙线或未接可配置最多重试一次。

## 查询结果

`GET /api/integrations/ai-voice/batches/{external_id}`

响应中的 `items` 包含客户标识、执行状态、是否接通和拨打次数。常见状态为 `preparing`、`generating`、`review`、`queued`、`dialing`、`played`、`failed`、`canceled`、`stopped`。 `played` 表示服务端已发送完整提示音。

## 停止联系

`POST /api/integrations/ai-voice/stop-calling`，请求体示例 `{"phone":"+12025550120"}`，成功返回 HTTP 204。该企业已经排队或未来导入的该号码都会在拨号前受停呼检查。

## SkyAPI 和本地语音配置

将 SkyAPI 接入令牌放在 `data/skyapi.token`，文件权限设为 `0600`。如需使用其他私有位置，设置 `SKY_CARD_SKYAPI_TOKEN_FILE` 指向令牌文件。后端仅使用 `https://skyapi.ljazg.com/v1/chat/completions` 和 `deepseek-v4-flash`，用于生成、检查话术和按语义质检确认脱敏的坐席片段。

普通话通过本地 eSpeak 合成。系统安装 eSpeak 时可直接使用；OpenWrt 可将已验签的 eSpeak 和用户态依赖解到录音目录同级的 `ai-voice/espeak` 下，保留其 `usr/bin`、`usr/lib` 和 `usr/share` 路径。备份时，按权限保管 `ai-voice/private.key` 与加密数据。
