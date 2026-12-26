# 国际机单节点开箱验收

2026-12-25 在 `feat/intl-single-node` 分支的开发版本上验证。国际机运行 Debian 12，2 核，约 1.9 GiB 内存。测试库、测试账号和网络均独立于现网。以下结果仅覆盖测试样本。

## 停止分配与并发重试

`TestMailHubDirectAllocationRace` 通过兼容路由发起空请求体的 `POST /api/v1/mailboxes/direct`。使用独立 PostgreSQL 17 测试库和模拟的 Stalwart 目录，先持有目标域名的事务锁，再等开箱请求阻塞于该锁。这样可确定开箱已选定域名，尚未调用邮件内核。

| 操作 | 实测结果 |
| --- | --- |
| 前一次请求尚未完成，再次使用同一个幂等键 | HTTP 409，含 `Retry-After` |
| 提交停分配设置并释放锁 | 首次请求返回 HTTP 409，内核创建次数为 0 |
| 恢复分配后使用原键重试 | HTTP 201，获得授权域名下的随机邮箱和一次性密码 |
| 再次使用原键 | 同一邮箱，含 `X-Idempotency-Replayed: true`，不再返回密码，内核累计创建 1 次 |

原先第二步返回 HTTP 400。修复后，直接开箱在选域前后遇到停止分配均返回 409。管理后台和手工指定前缀的创建接口保留原有的错误映射。域名对账保留分配设置，已存在的邮箱仍能列出。

在 MCMS 根目录执行以下命令可复测。先将 `MCMS_TEST_POSTGRES` 设为可创建临时 schema 和 pg_trgm 扩展的独立测试库连接串。缺少此变量会跳过数据库用例。

```sh
go test -count=1 -v ./internal/receive ./internal/domain -run 'TestMailHubDirectAllocationRace|TestOpenDirectMailbox|TestDomainAllocation'
```

## 首轮验证范围与回退

- 本地使用 Go 1.25.9 运行 `go test -count=1 ./...` 和 `go vet ./...`。前端通过 185 个 Vitest 用例、35 个 Node 生命周期用例和生产构建。
- Linux amd64 通过 7 个包的 178 个顶层测试，均无跳过。其中 receive 81、domain 23、auth 2、inbox 16、integration 14、ops 31、domaincore 11。测试按包分批执行，使用 PostgreSQL 17.12。独立的 Stalwart v1.0.3 实例用于 `TestIsolatedStalwartDomain`。
- 原生 Stalwart 在 `Domain.enable=false` 时仍接受了测试地址的 SMTP RCPT 请求。验收暂停收信时应单独核实收件策略的 SMTP 响应。域名停止分配、域名暂停收信、单邮箱禁用是三个独立场景。
- 试验未切换 DNS、MX、TLS 或 MailHub 服务。独立测试进程已停止，MailHub 的 `/health/ready` 在测试前后均为 HTTP 200。若仅需撤回停止分配操作，在域名设置恢复新邮箱分配即可。撤回兼容入口时，关闭 `MCMS_MAILHUB_COMPAT` 并重启对应 MCMS 实例。保留已停止分配的域名设置，避免旧版本忽略该设置后继续开箱。

## 第二轮：隔离预览与 SMTP 验收

2026-12-25 在同一台国际机的独立网络命名空间运行 MCMS、PostgreSQL 17.12 和 Stalwart 1.0.3。仅使用合成测试邮件和私有测试证书。预览二进制 SHA-256 为 `00acf8821338613bf470d36561e76906205c1c06448a119ef96b347fa9a356cb`。本轮未导入现网账号或邮件，未验证真实公网收发、迁移、负载上限和生产切换。

- 17 项分配、开箱、兼容路由、账号停用等针对性测试在单独的 PostgreSQL 测试库通过。另用真实内核验证开箱、请求重放、跨域拒绝、停止分配、目录对账及旧地址继续收信。临时 API Key 已删除。
- 兼容路由实测可查收件箱、正文、附件和原文；原生工作台接口另验证了正文搜索、附件字节、EML、已读、星标及文件夹移动。登录入口通过 SSH 本地转发验证，未新增宿主机公网监听。
- 初始仅停用 Stalwart 权限时 SMTP 仍接受地址。更新并重复安装收件策略后，停用账号的主地址与明确别名均返回 451，同域对照地址仍为 250；停用期间新登录失败。恢复后两地址均返回 250，旧信仍可读。暂停域名返回 451，恢复后返回 250。
- 已知限制：该内核的 `x:Account/get` 实测未返回 `state`。限域 Open API 替换别名时，既有一致性保护拒绝请求并返回 502。本次通过超级管理员设置测试别名，未放宽限域保护。
- 预览单元绑定临时网络单元，24 小时后或主机重启时停止。提前回退仅需在本次试验主机执行 `systemctl stop mcmsic-net.service`，检查 `systemctl list-units 'mcmsic-*'` 和原系统 `/health/ready`。停止不会删除试验数据，不涉及 MailHub 回灌。
