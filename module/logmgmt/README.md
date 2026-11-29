# module/logmgmt

登录日志与操作日志。

## 它提供什么

- **登录日志** —— IAM 的每个登录生命周期事件（成功、失败、登出）由
  `servicelogmgmt.RecordLoginEvent` 写进 `login_logs` 表；它是 `Register` 通过
  `authn.AddLoginObserver` 添加的登录观察者。查询接口：`GET /api/log/loginlog[/:id]`。
- **操作日志** —— 框架的审计记录下的每一次操作由 `servicelogmgmt.RecordOperation`
  写进 `operation_logs` 表；它是 `Register` 通过 `audit.Register` 登记的出口。
  查询接口：`GET /api/log/operationlog[/:id]`。框架记的是它自己处理的增删改查
  （请求和响应就是模型本身的动作，单条或批量）；声明了自己请求、响应类型的动作，
  以及导入、导出、流，不在其中。
- **保留期清理** —— `servicelogmgmt.Cleanup` 删除超过保留期的行，分批进行，每批一个独立事务。

## 接入

```go
import "github.com/hydroan/gst/module/logmgmt"

logmgmt.Register()
```

**必须打开审计**（`AUDIT_ENABLED=true` 或配置键 `audit.enabled`），没开就让启动失败：
一张悄悄空着的操作日志表，看起来就像「什么操作都没发生过」。

清理任务随注册自动登记，不用另外接线。

复制到业务项目：

```sh
gg module copy logmgmt
```

复制过去的 service 包不会自己添加登录观察者，也不会自己登记操作日志的出口：项目自己的装配代码各调用一次
`authn.AddLoginObserver(servicelogmgmt.RecordLoginEvent)` 和
`audit.Register(servicelogmgmt.RecordOperation)`，没调之前 `gg check` 不通过。
另外两步会作为提示打印出来：在配置里打开审计；在项目自己的 cronjob 装配里登记清理任务。

## 配置

| 键 | 默认 | 它约束什么 |
| --- | --- | --- |
| `AUDIT_ENABLED` / `audit.enabled` | `false` | 框架记不记操作；用这个模块必须打开 |
| `AUDIT_EXCLUDE_OPERATIONS` / `audit.exclude_operations` | `list,get` | 哪些操作不记；默认不记读取 |
| `LOGMGMT_RETENTION` / `logmgmt.retention` | 90 天 | 两张表的行保留多久 |
| `LOGMGMT_CLEANUP_CRON` | 每小时一次 | 清理任务的调度表达式；注册发生在包初始化阶段，早于配置文件加载，所以只读环境变量 |

## 深入

- **[TENANT.md](TENANT.md)** —— 两张表都是平台级审计数据，读取跨租户；多租户部署开放查询接口之前先读。
