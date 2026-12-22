# NetPulse

家里的主机每 30 秒报一次平安。云端连续 95 秒收不到信号时，通过 Server酱 Max 提醒你。连接恢复后，再发一条带断网时长的通知。

支持多人共用一个服务端，每个 SendKey 绑定一台主机。用命令行查状态和历史，数据保存在 SQLite。

如需排查断网原因，可在家中主机启用[本地诊断](cmd/netpulse-plus/README.md)，对照主路由、Mesh、DNS、外网和云端心跳的记录。默认只在本地保存，可选恢复后发送诊断摘要。

## 手机与 SendKey

1. 打开 [Server酱 Max 控制台](https://max.ft07.com/)，用邮箱验证码注册或登录。在「App 下载与登录」安装 **Server酱 Max**（Android / iOS）。
2. 用 App 扫网页二维码，或用同一邮箱登录。允许通知，在「我的 → 本机诊断」发一条测试推送。
3. 到网页「Key 管理」或 App 底部「Key」，复制你的**专属推送地址**（`https://数字账号.max.ft07.com`）和 **SendKey**（以 `scx-` 开头）。[官方图文教程](https://doc.max.ft07.com/quickstart/)

原 Server酱³ 用户可按[迁移指南](https://doc.max.ft07.com/quickstart/sc3/)开启「旧 Key 接管」，继续用原来的 `sctp` Key。

## 部署

下面以 Linux、systemd 和 Go 1.24+ 为例。在两台机器上分别进入源码目录，执行对应的一段。

### 公网服务器

```sh
go build -trimpath -ldflags="-s -w" -o netpulse-server ./cmd/server
sudo install -m 755 netpulse-server /usr/local/bin/
sudo install -m 644 deploy/netpulse-server.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now netpulse-server
```

服务端监听 `127.0.0.1:18369`。为公网 IP 配置有效的 HTTPS 证书，把 [反向代理片段](deploy/Caddyfile) 放进 Caddy 对应的 HTTPS 站点并重载。服务地址为 `https://公网IP/netpulse`。

### 家中主机

用 Bash 执行。将 `192.0.2.1` 换成监控服务器的公网 IP。每位用户在自己的主机上依次输入本人的 Max 推送地址和 SendKey，服务端核对两者后自动注册。

```bash
go build -trimpath -ldflags="-s -w" -o netpulse ./cmd/netpulse
sudo install -m 755 netpulse /usr/local/bin/
sudo useradd --system --user-group --home-dir /var/lib/netpulse --no-create-home --shell /usr/sbin/nologin netpulse
sudo install -d -m 700 -o netpulse -g netpulse /var/lib/netpulse
sudo install -m 644 deploy/netpulse.service /etc/systemd/system/
sudo systemctl daemon-reload
read -rp 'Max 推送地址 ' push
read -rs -p 'SendKey ' key && echo
printf '%s\n' "$key" | sudo -u netpulse netpulse init https://192.0.2.1/netpulse 家中网络 "$push" &&
  sudo systemctl enable --now netpulse
unset key push
sudo netpulse status
```

首次绑定成功会收到「🟢 家中网络 · 监控已开启」。云端加密保存 SendKey，后续连接使用独立令牌。迁移时保留客户端的 `/var/lib/netpulse/` 和服务端的 `/var/lib/netpulse-server/`。

## 什么时候会收到通知

- **🔴 可能已断网**　连续 95 秒没收到信号时发送。持续提醒默认开启，离线满 30 分钟、2 小时各提醒一次，之后每 12 小时提醒一次。
- **🟢 已恢复**　显示断网时间、恢复时间、中断时长和今日次数。持续提醒自动停止。
- **🟡 短暂中断，已恢复**　发出断网提醒前已经恢复，只发一条。10 分钟内反复断网 3 次时合并提醒，稳定 2 分钟后再通知。

## 查询与维护

| 家中主机 | 用途 |
| --- | --- |
| `sudo netpulse status` | 当前状态、今日和本月断网次数、本月在线率 |
| `sudo netpulse history` | 最近 10 次断网的时间及持续时长 |
| `sudo netpulse pause 30m` | 暂停告警 30 分钟，到期自动恢复 |
| `sudo netpulse resume` | 提前结束维护 |
| `sudo netpulse reminders off` | 只关闭持续提醒，保留断网和恢复通知 |
| `sudo netpulse reminders on` | 重新开启持续提醒 |

家里断网时，可在云端运行 `sudo netpulse-server status`。用 `sudo netpulse-server notifications --today` 查看今天的推送结果，用 `sudo netpulse-server history --today` 查看断网记录。

换用 Max 新 Key 时，在家中主机执行以下命令。推送受理后自动切换，历史记录保留。

```bash
read -rp 'Max 推送地址 ' push
read -rs -p 'Max SendKey ' key && echo
printf '%s\n' "$key" | sudo netpulse rekey "$push"
unset key push
```

时间按北京时间显示。断网时间取最后一次正常连接与首次漏报的中点。在线率按本月实际监测时长计算，扣除维护、停用和已确认的监控服务中断时段。

多人共用服务端时，参见[用户管理、故障检查与加密备份](deploy/operations.md)。
