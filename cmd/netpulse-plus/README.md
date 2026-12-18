# NetPulse 本地断网诊断

云端报告心跳中断时，家里的路由器、Mesh 节点和外网是否还能访问？在已运行 NetPulse 客户端的 Linux 主机上启动可选的 `netpulse-plus`，即可保存对照记录。它每 30 秒读取一次 `/v1/status` 并独立采样，不上报心跳，不监听入站端口。原客户端和服务端无需升级。

## 先做一次检测

按[主项目说明](../../README.md)完成客户端绑定。下面的命令从仓库根目录执行，需要 Go 1.24+。请准备一台持续开机的 Linux 主机，校准时间，安装系统的 `ping` 工具。

```bash
go build -trimpath -o bin/netpulse-plus ./cmd/netpulse-plus
sudo install -m 755 bin/netpulse-plus /usr/local/bin/
sudo -u netpulse sh -c 'umask 077; set -C; cat > /var/lib/netpulse/plus.json' <<'EOF'
{
  "Gateway": "10.0.0.1",
  "Mesh": [],
  "DNS": ["example.org", "example.com"],
  "HTTPS": ["https://example.org/", "https://example.com/"],
  "Notify": false
}
EOF
```

将 `plus.json` 中的示例地址换成自己的设备和允许定期访问的检测站点。修改后运行 `sudo -u netpulse netpulse-plus check`。此命令只采一轮，显示各项结果和检查耗时，不写入数据库，也不推送。

| 配置项 | 含义 |
| --- | --- |
| `Gateway` | 主路由的私有 IPv4 地址，同时检查 ICMP 和 HTTP 管理页。返回 401 或 403 也表示页面可达。 |
| `Mesh` | 可选的节点地址数组，按填写顺序编号，最多 8 台。只添加通常会回应 ping 的节点。 |
| `PC` | 可选的电脑私有 IPv4 地址。休眠或关机不会触发家庭故障。 |
| `DNS` 与 `HTTPS` | 每项填 1 至 3 个检测目标。每组按顺序尝试，任一成功即通过。HTTPS 地址不能包含用户信息、查询参数或片段。 |
| `Direct` | 可选的 IP 与端口，例如 `192.0.2.1:443`。请替换为自己的可用服务。连接仅用于判断不依赖 DNS 的 TCP 是否可达。 |
| `XiaomiModel` | 可选的小米路由器硬件型号。启用后从网关的公开 `init_info` 接口读取版本，型号不符或接口不可用时忽略。不需要管理密码。 |
| `Notify` | 默认关闭，仅保留本地记录。开启前请按下方说明设置个人推送通道。 |

如果使用自定义目录，在子命令前加 `-state 目录`，同步调整服务文件。客户端目录权限应为 700，配置及绑定文件为 600。系统没有 ping 或禁止 ICMP 时会显示未知，先用服务账户验证权限。请勿仅为此让整个服务以 root 运行。

## 运行和回放

```bash
sudo install -m 644 cmd/netpulse-plus/netpulse-plus.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now netpulse-plus
sudo -u netpulse netpulse-plus samples
sudo -u netpulse netpulse-plus history
```

要回看凌晨故障，可使用 `sudo -u netpulse netpulse-plus -from '2025-01-01 03:00' samples`。把日期和时间替换为实际的北京时间，程序会按时间顺序显示从该分钟起一小时内的记录。

- `samples` 显示最近 10 次采样，`history` 显示最近 20 份恢复报告，时间为北京时间。采样、未结束的故障和通知状态一起保存到 `plus.db`，采样和已结束报告保留 30 天。云端鉴权令牌和探测原文不进入该数据库。
- 连续两轮异常才确认，仅云端查询失败时需三轮。之后连续两轮正常才结案。网关 ICMP、IP 直连和电脑仅作旁证。查询失败、服务端监控中断和心跳中断分别记录，已匹配本地报告的云端事件不会重复生成报告。
- 采样相隔超过 95 秒会标记缺口。采集主机断电时无法看到家中状态。固件前后变化只提示可能的升级，确认原因仍需路由器日志。探测点自身故障、禁用 ICMP 或地址变化也会影响结果。
- 更改配置后重启 `netpulse-plus`。停用时执行 `sudo systemctl disable --now netpulse-plus`。原有 `netpulse` 服务可独立运行。

## 可选的 Server酱 Max 恢复报告

原有云端掉线和恢复提醒继续工作。若只需本地排查，保持 `Notify` 关闭即可。开启后，网络恢复时还会向个人 Max 通道发送诊断摘要，包括时间、节点编号、异常类型和可用的固件版本。云端不会下发 SendKey。

```bash
read -rs -p 'Max SendKey ' key && echo
printf '%s\n' "$key" | sudo -u netpulse netpulse-plus set-key
unset key
```

再把 `Notify` 改为 `true`，重启 `netpulse-plus`。仅支持 Max 原生密钥，不跟随推送重定向。密钥以 AES-GCM 密封保存到 `plus.cred`，依赖原客户端的 `binding`。能读取这两个文件的账户可恢复密钥，请保护目录和备份。更换密钥或重新绑定后需重新执行 `set-key` 并重启。

已知的维护时段静默。查询不可用时无法获知新的维护请求。仅在外网与云端状态正常、心跳在线时尝试投递。连接建立前失败或明确限流会退避重试，最多重试 6 次。超过 24 小时停止投递。已提交但回执不明时保留记录，避免重复打扰。

| 历史标记 | 说明 |
| --- | --- |
| `local` / `muted` | 仅本地保存 / 静默 |
| `pending` / `sending` | 等待发送 / 发送中 |
| `sent` | Max 已受理，手机实际显示取决于客户端和系统设置 |
| `unknown` / `failed` / `expired` | 受理情况不明 / 失败 / 已过期 |

## 验证

`go test ./...` 覆盖故障判别、重启与恢复、维护静默、心跳关联、凭据保护和推送去重。推送测试使用模拟传输，不调用真实 Max 服务。文件权限相关测试在 Linux 上执行。
