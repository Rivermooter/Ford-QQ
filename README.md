# Ford-QQ

[Rivermooter](https://github.com/Rivermooter/Rivermooter) 默认的 QQ 接入端，连接 [QQ 官方机器人](https://bot.q.qq.com/wiki/develop/api-v2/)。`ford-qq` 主动连接 QQ 网关和 Ford，不用扫码登录个人号，不监听公网端口。

```text
QQ 开放平台 ← WebSocket 收事件 / HTTPS 发消息 → ford-qq → Ford /v1/adapter
```

**从旧仓库迁移**：OneBot v11、NapCat 和 `fakeqq` 的代码与历史已移至 [Ford-QQ-NapCat](https://github.com/Rivermooter/Ford-QQ-NapCat)。旧克隆请先执行 `git remote set-url origin https://github.com/Rivermooter/Ford-QQ-NapCat.git`，再另行克隆本仓库。两种接入端的配置不能混用。

## 运行

1. 在 [QQ 开放平台](https://q.qq.com/) 创建机器人，确认有长连接和所需消息权限。将 AppID、AppSecret 分别放入 `QQ_APP_ID`、`QQ_APP_SECRET` 环境变量。测试账号和群须符合平台的接入范围。
2. 在 [Ford](https://github.com/Rivermooter/Ford) 配置 `platform: qq`、`accounts: [main]` 的接入端。两端的 `QQ_ADAPTER_TOKEN` 值要一致，这是 Ford 的凭据，不是 QQ 的 AppSecret。
3. 复制 [配置示例](examples/ford-qq.yaml)，按需修改 Ford 地址和账号名。跨公网请用 `wss://`。一个进程接一个机器人，多个机器人使用不同的 `account`，不要与 OneBot 共用同一账号名。
4. 用 Go 1.26 或更新版本构建并启动：

```sh
cp examples/ford-qq.yaml ford-qq.yaml
CGO_ENABLED=0 go build -o ford-qq ./cmd/ford-qq
./ford-qq -config ford-qq.yaml
```

## 消息与路由

| QQ 事件 | Rune 会话 | 发送者 |
| --- | --- | --- |
| `C2C_MESSAGE_CREATE` | `private`，`chat_id` 为 `user_openid` | `user_openid` |
| `GROUP_AT_MESSAGE_CREATE` | `group`，`chat_id` 为 `group_openid`，`mentioned_me` 为真 | `member_openid` |

Ford 的路由要填写对应的 OpenID，例如 `group:<group_openid>`，不能填数字群号。不同应用的 OpenID 不能混用。只在已授权的会话中启用路由。

首版收发纯文字，跳过无文字的事件，不支持频道、附件或富媒体发送。回复时用 Ford 提供的 `reply_to_message_id` 作为 QQ 的 `msg_id`；无引用的主动消息受平台权限和频控约束。断线后尝试从已处理的事件序号恢复，进程重启后重新登录。

## 验证

`CGO_ENABLED=0 go test ./...` 使用本地模拟的 QQ HTTPS、WSS 网关和 Ford，覆盖鉴权、心跳、重连、私聊和群聊回复，不需要真实凭据。协议见 [鉴权](https://bot.q.qq.com/wiki/develop/api-v2/dev-prepare/interface-framework/api-use.html)、[事件订阅](https://bot.q.qq.com/wiki/develop/api-v2/dev-prepare/interface-framework/event-emit.html) 和 [Rune v0.2](https://github.com/Rivermooter/Rune/blob/main/spec/v0.2.md)。

[MIT](LICENSE)
