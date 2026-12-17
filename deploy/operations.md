# NetPulse 服务端管理

先在公网服务器运行 `sudo netpulse-server users`，找到用户的 8 位 ID。下面的 `0123abcd` 和 `192.0.2.1` 分别替换为实际 ID 和公网 IP。

## 查询和管理用户

以下命令在公网服务器上用 sudo 执行。老客户端可以继续上报，管理员可以直接替用户设置持续提醒。

| 命令 | 用途 |
| --- | --- |
| `netpulse-server status` | 查询当前状态、待发通知和失败记录 |
| `netpulse-server history --today` | 查看今天发生或延续到今天的中断 |
| `netpulse-server notifications --today --id=0123abcd` | 按用户查询今日推送结果 |
| `netpulse-server stats --month` | 查看本月监测时长、排除时长和在线率 |
| `netpulse-server reminders 0123abcd off` | 关闭持续提醒，改为 on 可重新开启 |
| `netpulse-server disable 0123abcd` | 停止接收该用户的心跳，取消排队中的通知 |
| `netpulse-server enable 0123abcd` | 启用原绑定 |
| `netpulse-server unbind 0123abcd` | 旧令牌失效，重装后用原 SendKey 再次 init，保留历史 |
| `netpulse-server delete 0123abcd --confirm` | 永久删除用户、绑定和在库历史 |

推送记录保留 90 天，断网历史长期保留。一次通知的多次尝试共用事件编号。Max 受理后可用消息 ID 对照控制台的投递记录。失败记录显示在查询结果里。不同用户可以并行发送，同一用户按顺序发送。

## 检查公网入口

在公网服务器的 `/etc/netpulse/server.env` 填写以下两项，重启 `netpulse-server`。

```ini
NETPULSE_URL=https://192.0.2.1/netpulse
NETPULSE_ADMIN=0123abcd
```

云端每 30 秒经本机反向代理检查 HTTPS 证书和健康接口，并检测推送站点的网络连通性。至少两位用户同时失联且占在监测用户半数以上时提前复核。确认监控服务异常后单独提醒管理员，暂停新增家庭告警。用户恢复连接后继续计时。

在外部主机检查服务，正常返回 HTTP 204 和 `X-Netpulse: ok`。

```sh
curl -fsSI https://192.0.2.1/netpulse/v1/health
```

### 独立监测公网服务器

在另一台 Linux 主机上，从源码目录用 Bash 执行。此服务独立保存管理员的 Max 凭据，轮换该 Key 后也要重新加密并重启 `netpulse-watch`。

```bash
go build -trimpath -ldflags="-s -w" -o netpulse-watch ./cmd/server
sudo install -m 755 netpulse-watch /usr/local/bin/
sudo install -d -m 700 /etc/netpulse
echo NETPULSE_URL=https://192.0.2.1/netpulse | sudo tee /etc/netpulse/watch.env
read -rs -p '管理员 Max SendKey ' key && echo
printf '%s' "$key" | sudo systemd-creds encrypt --with-key=host --name=admin.key - /etc/netpulse/admin.cred
unset key
sudo install -m 644 deploy/netpulse-watch.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now netpulse-watch
```

外部主机每分钟检查一次。其他站点能访问、监控入口连续四次不可达时通知管理员，连续两次恢复后再通知。可用 `journalctl -u netpulse-watch` 查询。

## 加密备份

在公网服务器从源码目录执行。保管好 `/etc/netpulse/backup.key`，单独保存一份到安全位置，恢复时需要同一把密钥。

```bash
sudo install -d -m 700 /etc/netpulse /var/backups/netpulse
sudo sh -c 'umask 077; test -f /etc/netpulse/backup.key || openssl rand -out /etc/netpulse/backup.key 32'
sudo install -m 644 deploy/netpulse-backup.service deploy/netpulse-backup.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now netpulse-backup.timer
sudo systemctl start netpulse-backup.service
sudo ls /var/backups/netpulse/
```

每天北京时间 03:10 自动生成加密快照，包含数据库和主密钥。保留最近 7 个日备份和 4 个周备份。每次备份会解密回读，并校验数据库、外键和主密钥。

将下方日期换成实际备份日期。恢复目录必须是新目录，恢复后先核对用户和历史。

```sh
sudo netpulse-server verify /var/backups/netpulse/day-2026-01-01.npb
sudo netpulse-server -state /var/lib/netpulse-restored restore /var/backups/netpulse/day-2026-01-01.npb
sudo netpulse-server -state /var/lib/netpulse-restored users
sudo netpulse-server -state /var/lib/netpulse-restored history
```
