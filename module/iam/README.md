# module/iam

身份、凭证与会话。

账号、凭证、邮箱和资料落在 MySQL 的四张表里，会话完全活在 Redis 里，两者只靠一个 user id 相连。

## 它提供什么

- **账号** —— `users`、`password_credentials`、`email_identities`、`profiles` 四张表。注册、登录、登出、改密码、管理员重置密码。
- **会话** —— 一个不透明 cookie 背后是 Redis 里的快照，配套自服务与管理员两个视角的列表和吊销接口。
- **防爆破** —— 失败的登录在 Redis 里按「地址对账号」「账号」「地址」三个范围计数，到了上限在一个窗口内拒绝；注册按地址限次数。
- **用户管理** —— 建号、列表、查询、更新，以及吊销任意用户的会话。

## 接入

```go
import "github.com/hydroan/gst/module/iam"

iam.Register()
```

**必须在 authz 之前注册**：`Authz` 读的是 `IAMSession` 放到请求上的 subject 和 tenant。

**Redis 是硬依赖，不是缓存**：会话不落库，没有 Redis 谁也认证不了。所以注册时就会检查
`Redis.Enabled`，没开直接让启动失败——这件事该在部署还能改配置的那一刻说。

复制到业务项目：

```sh
gg module copy iam
```

## 配置

模块的设置是框架配置里的 `[iam]` 段，取值按「环境变量 > 配置文件 > 默认值」：

| 键 | 环境变量 | 默认 | 它约束什么 |
| --- | --- | --- | --- |
| `session_expiration` | `IAM_SESSION_EXPIRATION` | `8h` | 会话寿命，登录时定死 |
| `session_user_state_ttl` | `IAM_SESSION_USER_STATE_TTL` | `30s` | 用户状态缓存最多能陈旧多久 |
| `login_failure_limit` | `IAM_LOGIN_FAILURE_LIMIT` | `5` | 一个地址对一个账号失败几次后被拒；一个账号在所有地址上的合计、一个地址对所有账号的合计，上限各是它的 4 倍 |
| `login_failure_window` | `IAM_LOGIN_FAILURE_WINDOW` | `15m` | 失败的登录记多久，也就是被拒多久 |
| `root_password` | `IAM_ROOT_PASSWORD` | 无 | 第一次启动时写入内置 root 账号的口令；没配就不写，已存在的不动 |

框架启动时和其余配置一起加载这个段：值读不出来或不合法（时长不大于 0、上限小于 1、窗口不是整毫秒），启动直接失败并点名，
而不是让第一个用到它的请求失败。启动以后再改环境变量不生效。项目不用为此写任何代码，`gg module copy` 复制过去的也一样。

复制过去的配置结构体（`service/iam/iamconfig`）不要改：框架自带的那一份也会被编进项目，两份的键、类型、默认值必须完全一样，
不一样启动直接报错。要换值用环境变量或配置文件；升级 gst 后框架改了 `[iam]` 的键或默认值，要重新 `gg module copy iam`。

注册接口没有配置项：一个地址每小时最多尝试 30 次。测试里要建更多账号时用 `CreateAccount` 直接写入，不走注册接口。

## 部署

登录失败和注册都按客户端地址计数。服务前面有代理或负载均衡时，必须把它的网段写进 `server.trusted_proxies`：
没写时所有客户端的地址都是代理的地址，全站 15 分钟内累计 20 次登录失败，全站登录就答 429。

## 深入

- **[SESSION.md](SESSION.md)** —— 会话怎么存、每个请求怎么校验、吊销时到底动了哪些键。
  会话不落库，所以这部分的行为全部由 Redis 的键布局决定，值得单独读。
- **[TENANT.md](TENANT.md)** —— 开启多租户后，哪些接口属于租户、哪些跨租户、哪些只认当前登录主体。
