# NetPulse

家里的主机每 30 秒报一次平安。云端连续 95 秒收不到信号时，通过 Server酱³ 提醒你。连接恢复后，再发一条带断网时长的通知。

支持多人共用一个服务端，每个 SendKey 绑定一台主机。用命令行查状态和历史，数据保存在 SQLite。

## 手机与 SendKey

1. 安装 [Server酱³ App](https://sc3.ft07.com/client)。iPhone 选 App Store，安卓选应用商店或 APK。
2. 在 [Server酱³ 官网](https://sc3.ft07.com/) 按提示注册或登录。进入 [SendKey 页面](https://sc3.ft07.com/sendkey)，复制以 `sctp` 开头的完整 SendKey。
3. 在 App 用同一个 SendKey 登录，允许通知。客户端首次绑定后，手机会收到「家中网络监控已开启」。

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

用 Bash 执行，将示例 IP 换成服务器公网 IP。绑定时粘贴 SendKey 并回车。

```bash
go build -trimpath -ldflags="-s -w" -o netpulse ./cmd/netpulse
sudo install -m 755 netpulse /usr/local/bin/
sudo useradd --system --user-group --home-dir /var/lib/netpulse --no-create-home --shell /usr/sbin/nologin netpulse
sudo install -d -m 700 -o netpulse -g netpulse /var/lib/netpulse
sudo install -m 644 deploy/netpulse.service /etc/systemd/system/
sudo systemctl daemon-reload
read -rs -p 'SendKey ' key && echo
printf '%s\n' "$key" | sudo -u netpulse netpulse init https://192.0.2.1/netpulse 家中网络
unset key
sudo systemctl enable --now netpulse
sudo netpulse status
```

首次绑定时云端加密保存 SendKey，后续连接使用独立令牌。迁移时保留客户端的 `/var/lib/netpulse/` 和服务端的 `/var/lib/netpulse-server/`。

## 查询与维护

| 家中主机 | 用途 |
| --- | --- |
| `sudo netpulse status` | 当前状态、今日和本月断网次数、本月在线率 |
| `sudo netpulse history` | 最近 10 次断网的时间及持续时长 |
| `sudo netpulse pause 30m` | 暂停告警 30 分钟，到期自动恢复 |
| `sudo netpulse resume` | 提前结束维护 |

家里断网时，可在云端运行 `sudo netpulse-server status` 或 `sudo netpulse-server history`。

时间按北京时间显示。断网时间取最后一次正常连接与首次漏报的中点。持续离线只提醒一次，10 分钟内断网 3 次后合并提醒，稳定 2 分钟再通知。
