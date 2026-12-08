# AI 语音外呼接口

企业的接入密钥由系统管理员在「策略与任务 → AI 语音外呼 → 企业接入」生成。以 HTTPS 访问接口，请求头使用 `Authorization: Bearer <企业密钥>`。轮换密钥后，旧密钥立即失效。

## 提交批次

`POST /api/integrations/ai-voice/batches`

```json
{
  "external_id": "followup-2026-12-01",
  "batch_date": "2026-12-01",
  "starts_at": "2026-12-01T15:30:00+08:00",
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
- `batch_date` 使用 `YYYY-MM-DD`，用于后台识别外呼日期。旧调用省略此字段时使用批次创建日（北京时间）。可选的 `starts_at` 为带 UTC 偏移的 RFC 3339 时间。该时间会预填到后台审批页，管理员可以调整。省略时由管理员填写。
- 场景支持 `appointment`（预约提醒）、`follow_up`（随访提醒）、`service`（服务提醒）和 `class_reminder`（上课提醒）。上课提醒还需 `course_name` 和带时区的 `class_starts_at`。
- 可选的 `health_condition` 加密保存，生成话术时作为 DeepSeek 调整语气的参考。请只填写病情，避免填写身份信息。话术以简短、温和的提醒为目标，并审核其中是否包含病情等私密信息。姓名与旧字段 `condition` 继续仅在本地加密保存。
- 首次提交成功返回 HTTP 202。同企业、同批次编号、同样内容的重试返回 HTTP 200 及 `existing: true`。同一编号的内容或日期变化返回 HTTP 409。两种成功响应均包含 `batch_date` 和 `starts_at`。未填写开始时间时，`starts_at` 为 `null`。
- 管理员试听并批准批次后，系统到点从号码资源调度与被叫同国家或地区、当前空闲且语音就绪的 SIM 卡。空闲卡可以同时拨打，线路释放后继续处理队列。号码池、拨打时区、允许拨打时段、并发和重试次数均无须提交。

## 查询结果

`GET /api/integrations/ai-voice/batches/{external_id}`

响应包含 `batch_date` 和 `starts_at`。每条 `items` 包含客户标识、执行状态、结果原因、是否接通和拨打次数。常见状态为 `preparing`、`generating`、`review`、`queued`、`dialing`、`played`、`failed`、`canceled`、`stopped`。 `played` 表示服务端已发送完整提示音。`queued` 配合 `line_wait` 表示等待同地区空闲卡。已拨出且未接或忙线时状态为 `failed`，`reason` 分别为 `no_answer` 或 `busy`，系统记录本次结果。

## 停止联系

`POST /api/integrations/ai-voice/stop-calling`，请求体示例 `{"phone":"+12025550120"}`，成功返回 HTTP 204。该企业已经排队或未来导入的该号码都会在拨号前受停呼检查。

## SkyAPI 和本地语音配置

将 SkyAPI 接入令牌放在 `data/skyapi.token`，文件权限设为 `0600`。如需使用其他私有位置，设置 `SKY_CARD_SKYAPI_TOKEN_FILE` 指向令牌文件。后端仅使用 `https://skyapi.ljazg.com/v1/chat/completions` 和 `deepseek-v4-flash`，用于生成、检查话术和按语义质检确认脱敏的坐席片段。

普通话通过本地 eSpeak 合成。系统安装 eSpeak 时可直接使用；OpenWrt 可将已验签的 eSpeak 和用户态依赖解到录音目录同级的 `ai-voice/espeak` 下，保留其 `usr/bin`、`usr/lib` 和 `usr/share` 路径。备份时，按权限保管 `ai-voice/private.key` 与加密数据。
