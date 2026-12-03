# cluster：多副本部署示例

一个用 `gg` 生成的最小项目，演示同一份代码在 Kubernetes 里起多个副本时框架的协调能力：定时任务每个调度时刻全部署只领一次、被打断的一轮换个副本再跑一次、常驻任务同一时刻只有一个副本在跑、一件事同一时刻只做一次、多个副本同时对空库建表、一个副本写进复制缓存的条目其余副本都跟上。定时任务、选主和锁都建在主库的租约表 `gst_leases` 上，协调能力本身不需要 Redis 或 etcd；复制缓存另外需要 Kafka 广播，示例的 iam 会话、跨副本的通知和副本共用的限流额度另外需要 Redis。

每个场景都给了制造故障和核对结果的命令，可以拿它在真实集群里检验这些能力。

## 里面有什么

| 文件 | 演示什么 |
| --- | --- |
| `cronjob/cronjob.go`、`configx/jobs.go` | `tick`：每 10 秒一轮，全部署只领一次；`local_tick`：每个副本各跑；`slow`：一轮跑 `JOBS_SLOW_SECONDS` 秒（默认 20），比 15 秒的租约长，靠续期保住；把它调到大于 30 秒，`slow` 就会跑过自己的下一个时刻 |
| `leader/leader.go`、`service/step_down/` | 常驻任务 `counter`：每秒在事务里给计数器追加下一个数字，并记下是哪一任写的；接手的副本从库里最后一个数字接着数。`POST /api/step-downs` 让当前副本的 leader 工作自己返回，用来看「工作提前返回」时框架怎么处理 |
| `lock/lock.go`、`dao/rebuild.go`、`service/rebuild/` | `POST /api/rebuilds` 在锁 `rebuild` 下跑，同时来第二个请求立刻 409；带 `"in_transaction":true` 则演示事务里拿锁被框架拒掉 |
| `dao/cache.go`、`component/cache.go`、`service/cache_entry/` | 复制缓存：每个副本在开始服务之前打开缓存，`POST /api/cache_entries` 写一条、`GET /api/cache_entries/:id` 只读本副本自己的那份、`DELETE /api/cache_entries/:id` 删一条；这三个动作也是 gRPC 的 `CreateCacheEntry`、`GetCacheEntry`、`DeleteCacheEntry`，另有两条流：`LoadCacheEntry` 客户端流一次灌一批，`ExchangeCacheEntry` 双向流逐个键问本副本的值，HTTP 上是 `/api/cache_entries/load`、`/api/cache_entries/exchange` 两条 WebSocket 路由 |
| `model/run.go`、`dao/run.go` | 每一轮定时任务、每一次锁下的运行：开始时记一行，跑完时补上结束时间，都写在工作自己的事务里；被打断的没有结束时间。`GET /api/runs`，也是 gRPC 的 `ListRun` |
| `model/counter_step.go`、`service/counter_step/` | 计数器的每个数字，和写它的那一任、那个副本。`GET /api/counter_steps`；`WatchCounterStep` 服务端流从某个数字之后一直推送，哪个副本都能服务，被切断的客户端换个副本从上次的数字接着读；HTTP 上是 WebSocket 路由 `/api/counter_steps/watch` |
| `model/flag.go`、`service/flag/` | 功能开关，全部署共用一张表：十个标准动作全开，含批量和 Patch，HTTP 的 `/api/flags` 和 gRPC 的 `CreateFlag`、`PatchFlag`、`CreateManyFlag` 等一一对应，Create 钩子给打开了却没写 percent 的开关补成 100，两种传输都经过它 |
| `model/notice.go`、`service/notice/` | 通知：`POST /api/notices` 把一条通知发到 Redis 频道，`/api/notices/watch` 是一条 WebSocket 连接，把连接打开期间发布的通知逐条推给客户端。连接接在哪个副本上就一直在哪个副本上，通知靠频道送到每个副本的连接。这个模型没写 `GRPC()`，它的流只走 WebSocket |
| `module/module.go`、`middleware/middleware.go`、`interceptor/interceptor.go` | iam 模块的登录和会话，authz 模块的角色、绑定和授权判定；会话检查和授权在 HTTP 上挂 `middleware.IAMSession()`、`middleware.Authz()`，在 gRPC 上挂 `interceptor.IAMSession()`、`interceptor.Authz()`。会话存在 Redis 里，三个副本共用，在哪个副本登录都算数；策略每个副本各存一份内存副本，一分钟从主库重载一次。内置的 root 账号由 iam 模块在第一次启动时播种，口令来自 `IAM_ROOT_PASSWORD` |
| `middleware/api_key_quota.go`、`interceptor/api_key_quota.go` | 按 API key 限流：带 `X-API-Key` 头（gRPC 是 `x-api-key` 元数据）的请求，每个 key 最多连发 4 个，之后每 15 秒补回一个；不带的请求不受限。两个限流器都写了 `WithRedis`，桶放在 Redis 里，三个副本共用一份额度 |
| `interceptor/served_by.go` | 项目自己的 gRPC 拦截器：每个经过项目拦截器的调用（健康与反射不经过）响应头带 `x-served-by`，写的是答话的副本，和行里的 `replica` 对得上 |
| `pb/` | `gg gen` 从声明了 `GRPC()` 的模型推导的 `.proto` 和 Go 代码，提交进仓库 |
| `Dockerfile` | 镜像：以非 root 用户运行，配置全部来自环境变量；PID 1 是 tini，方便从 Pod 里给进程发信号；带 curl、grpcurl 和 websocat，场景里在 Pod 里调本副本或集群内地址 |
| `deploy/k8s/` | 纯 YAML 清单：命名空间（强制 restricted 安全标准）、MySQL、Redis、单 broker Kafka（KRaft，给复制缓存广播用）、三副本 Deployment（探针、资源、只读根文件系统、停机宽限、滚动更新策略）、Service（HTTP 与 gRPC 两个端口）、集群内 gRPC 客户端用的 headless Service `cluster-grpc`、PodDisruptionBudget |
| `scripts/up.sh`、`scripts/down.sh` | 构建镜像、apply 清单、等就绪；整套删掉 |
| `scripts/collect-logs.sh` | 把每个副本、每一代容器的日志存到本地，供事后核对 |

每个副本写的行都带 `replica`（主机名:端口），框架的日志则带 `instance`（主机名加每次启动的随机串）；主机名就是 Pod 名，两边按它对得上。

## 起来

需要一个当前 `kubectl` 上下文能直接用本机 Docker 镜像的集群（OrbStack、Docker Desktop）：

```bash
examples/cluster/scripts/up.sh
```

改了代码再跑一遍 `up.sh`，它会重新构建镜像，并滚动重启副本换上新镜像。kind、minikube 这类看不到本机镜像的集群，照 `up.sh` 里的命令构建镜像后，先 `kind load docker-image gst-cluster:dev`（或 `minikube image load gst-cluster:dev`），再 `kubectl apply -f examples/cluster/deploy/k8s/`。

所有对象都在命名空间 `gst-cluster` 里。三个副本同时对空库建表：框架用数据库自己的锁（MySQL `GET_LOCK`、PostgreSQL advisory lock）让副本轮流准备表和播种，后到的副本看到表已经在，只补差异。要等多久由排在前面的副本决定，唯一的上限是启动探针的 `failureThreshold × periodSeconds`（这里是 150 秒），播种慢的项目按自己的耗时调它。

清单里的跨节点打散（`topologySpreadConstraints`）和 MySQL 持久卷（`volumeClaimTemplates`）已经写好，但注释掉了：单节点集群用不上，多节点集群按需打开。MySQL 的数据放在 Pod 自己的临时卷里，容器重启后还在，Pod 删掉就没了。

框架把各路日志都写进 stdout，一行一条 JSON，`logger` 字段标明是哪一路（`leader`、`cronjob`、`lock`、`gorm`、`access` 等）。Pod 删掉、容器重启，它的日志也随之消失，可核对一个场景要看参与过的每个副本的日志。所以做场景之前，先在后台启动日志采集，把每个副本、每一代容器的日志各存成 `cluster-logs/` 下的一个文件；正式环境里这件事由日志采集系统完成。

下面的场景会用到日志采集和几个小工具，先在当前终端里启动、定义好：

```bash
NS=gst-cluster
kubectl -n $NS port-forward svc/cluster 8080:8080 >/dev/null &
# 采集日志，全部核对完再 kill $COLLECTOR。
examples/cluster/scripts/collect-logs.sh cluster-logs >/dev/null 2>&1 &
COLLECTOR=$!
# logs [jq 条件]：采集下来的日志，去掉重复采集的行，按时间排好。例如 logs '.logger == "leader"'。
logs() { cat cluster-logs/*.log | jq -R -c "fromjson? | select(${1:-true})" | jq -s -c 'unique | sort_by(.ts) | .[]'; }
# 用应用自己的账号执行 SQL：sql 输出表格，sqlv 只输出值。
sql()  { kubectl -n $NS exec -i mysql-0 -c mysql -- sh -c 'MYSQL_PWD="$MYSQL_PASSWORD" exec mysql -ucluster -t cluster'; }
sqlv() { kubectl -n $NS exec -i mysql-0 -c mysql -- sh -c 'MYSQL_PWD="$MYSQL_PASSWORD" exec mysql -ucluster -N -B cluster'; }
# pods：没在停机的副本 Pod，一行一个。
pods() { kubectl -n $NS get pods -l app.kubernetes.io/name=cluster -o go-template='{{range .items}}{{if not .metadata.deletionTimestamp}}{{.metadata.name}}{{"\n"}}{{end}}{{end}}'; }
# holder NAME [条件]：正持有租约 NAME 的 Pod。instance 去掉最后一段随机串就是 Pod 名。
holder() {
  local i
  i=$(echo "SELECT instance FROM gst_leases WHERE name = '$1' AND expires_at_ms > UNIX_TIMESTAMP() * 1000 + MICROSECOND(NOW(3)) DIV 1000 $2" | sqlv)
  [ -n "$i" ] && echo "${i%-*}"
}
# 业务接口都在 iam 模块的会话检查和 authz 模块的授权之后：HTTP 带 cookie，gRPC 带 authorization 元数据。
# 会话绑定登录时的 User-Agent，框架只比对它的前两个名字；grpcurl 自报 grpcurl/<版本> grpc-go/<版本>，所以登录也用这个 UA。
UA='grpcurl/1.0 grpc-go/1.0'
# 启动时播种的 root 账号，口令在 Secret cluster 里；root 持有系统角色，哪条路由都能调，场景都用它。
ROOT_PASSWORD=$(kubectl -n $NS get secret cluster -o jsonpath='{.data.root-password}' | base64 --decode)
# login POD [USER PASSWORD]：在 POD 上登录，默认是 root，会话 id 放进 $SESSION。
login() {
  local pod=$1 user=${2:-root} password=${3:-$ROOT_PASSWORD}
  SESSION=$(kubectl -n $NS exec "$pod" -c cluster -- curl -s -c - -A "$UA" -X POST localhost:8080/api/login -H 'content-type: application/json' -d "{\"username\":\"$user\",\"password\":\"$password\"}" | awk '$6 == "session_id" {print $7}')
}
# api 路径 [curl 参数...]：经端口转发调 HTTP 接口，带上会话。
api() { local path=$1; shift; curl -s -A "$UA" -b "session_id=$SESSION" -H 'content-type: application/json' "localhost:8080$path" "$@"; echo; }
# rpc POD 参数...：在 POD 里用镜像自带的 grpcurl 调 gRPC，带上会话；地址 localhost:8081 是这个副本自己，cluster-grpc:8081 是集群内的地址。
rpc() { local p=$1; shift; kubectl -n $NS exec -i "$p" -c cluster -- grpcurl -plaintext -H "authorization: Bearer $SESSION" "$@"; }
login "$(pods | sed -n 1p)"
```

## 核对

每个场景做完都可以跑一遍。下面三条查询里，两条应该返回空结果，`missing` 应该是 0：

```bash
sql <<'SQL'
-- 计数器：每一任写的数字连成一段，各段互不交错；有交错，说明两任同时写过。
SELECT a.tenure, a.lo, a.hi, b.tenure, b.lo, b.hi
  FROM (SELECT tenure, MIN(seq) lo, MAX(seq) hi FROM counter_steps GROUP BY tenure) a
  JOIN (SELECT tenure, MIN(seq) lo, MAX(seq) hi FROM counter_steps GROUP BY tenure) b
    ON a.tenure < b.tenure AND a.lo <= b.hi AND b.lo <= a.hi;
-- 计数器：数字连续，没有缺号。
SELECT MAX(seq) - MIN(seq) + 1 - COUNT(*) AS missing FROM counter_steps;
-- 同一个共享定时任务、同一把锁，跑完的运行在时间上互不重叠。
SELECT a.name, a.replica, a.created_at, a.ended_at, b.replica, b.created_at, b.ended_at
  FROM runs a JOIN runs b
    ON a.kind = b.kind AND a.name = b.name AND a.id < b.id AND a.name <> 'local_tick'
   AND a.ended_at IS NOT NULL AND b.ended_at IS NOT NULL
   AND a.created_at < b.ended_at AND b.created_at < a.ended_at;
SQL
```

`seq` 上有唯一索引，两任同时写也可能表现为 leader 日志里的 `Duplicate entry` 错误，这同样说明出了问题。

每个调度时刻只领一次，看采集下来的日志。每一轮结束时 `cronjob` 那一路记一条带 `trace_id` 和调度时刻 `at` 的结果（`finished cronjob`、`cronjob interrupted` 等）；再跑的一轮带 `"rerun":true`，启动补跑的带 `"catch_up":true`。同一个共享任务、同一个 `at`、同样的 `rerun`，只该有一条，下面应该什么都不输出：

```bash
logs '.logger == "cronjob" and .trace_id != null and .name != "local_tick"' | jq -r '[.name, .at, (.rerun // false)] | @tsv' | sort | uniq -d
```

最后数一数记了哪些 WARN 和 ERROR：

```bash
logs '.level == "WARN" or .level == "ERROR"' | jq -r '[.level, .logger, .msg] | @tsv' | sort | uniq -c | sort -rn
```

场景本身会带来的，各场景里都写了：

- 停机打断的 `cronjob interrupted`、再跑的一轮让位给下一个时刻的 `cronjob gave up a round cut short`、跑超时跳过的 `cronjob skipped instants`；
- 数据库出故障时的 `lease renewal failed`、`lease lost`（带 `reason`）、`sql failed`、`slow sql detected`、`leader campaign failed`；
- 认领没答上来时的 `cronjob could not claim its instant, trying again`，以及重试到下一个时刻还没成的 `cronjob could not claim its instant`；
- 一轮跑过下一个时刻时的 `cronjob round is still running at its next instant`；
- 事务被数据库拖住超过 5 秒时的 `transaction held its connection for a long time`；
- 会话无效的调用：`iam session rejected`（WARN，`reason` 写明原因，Redis 连不上时是连接错误）；没带会话的调用不记 WARN，只在 gRPC 访问日志里记 `Unauthenticated`。
- 读到客户端截止时间的流（7.5 用 `-max-time 3` 读 `WatchCounterStep`）：gRPC 访问日志记 `DeadlineExceeded`，controller 那一路照例记一条 ERROR `service operation failed`（`context deadline exceeded`）；客户端自己停掉的流只记 `Canceled`，不记 ERROR。

除此之外的 WARN、ERROR 都值得查清楚。gRPC 的每个调用在 `grpc` 那一路记一条，`grpc_code` 是 gRPC 状态名、`path` 是 rpc 全名；没成功的都在这里：

```bash
logs '.logger == "grpc" and .grpc_code != "OK"' | jq -r '[.grpc_code, .path, .error] | @tsv' | sort | uniq -c
```

WebSocket 的每条连接在 `access` 那一路记一条，`status` 是握手的 101，`close_code` 是连接结束时的关闭码。第九组里出现的只有三种：1000 是正常结束，1001 是副本停机，1006 是客户端没发关闭帧就走了（`timeout` 结束 websocat 就是这样）。别的关闭码都值得查清楚：

```bash
logs '.logger == "access" and .close_code != null' | jq -r '[.close_code, .path] | @tsv' | sort | uniq -c
```

## 场景

场景按能力分组，一组里的几步连着做：前一步留下的状态就是后一步的起点。每组做完都跑一遍上面的「核对」。

### 一、定时任务

#### 1.1 每个时刻，全部署只领一次

```bash
api '/api/runs?kind=cron&name=tick&_sort_by=created_at%20desc&_size=10' | jq '.data.items'
api '/api/runs?kind=cron&name=local_tick&_sort_by=created_at%20desc&_size=10' | jq '.data.items'
```

`tick` 每 10 秒一行，`replica` 每次可能不同，哪个副本先抢到就由谁跑；`local_tick` 每 10 秒三行，每个副本一行。`slow` 每 30 秒跑 20 秒，期间租约表里 `cron:slow` 的 `expires_at_ms` 每 2 秒往后挪一次，这就是续期。

#### 1.2 一轮被打断：优雅停机与进程崩溃

等 `slow` 跑起来，删掉正在跑它的 Pod：

```bash
until P=$(holder cron:slow "AND unfinished_slot_ms = slot_ms"); do sleep 1; done
kubectl -n $NS delete pod "$P"
sleep 40
logs '.logger == "cronjob" and .name == "slow" and .trace_id != null' | jq -c '{at, msg, reason, rerun, instance}' | tail -3
echo "SELECT instance, slot_ms, unfinished_slot_ms, rerun_slot_ms FROM gst_leases WHERE name = 'cron:slow'" | sql
```

被删的 Pod 停机时，这一轮的 ctx 立刻结束，没跑完就交还租约，日志记 `cronjob interrupted`（`reason: shutting down`）。约 15 秒内，另一个副本发现它，为同一个调度时刻（`at` 不变）再跑一轮，日志带 `"rerun":true`。租约表里的时刻都是毫秒：`rerun_slot_ms` 记着再跑过的那个时刻；`slot_ms` 是最近领走的时刻，那一轮正在跑、或者没跑完时 `unfinished_slot_ms` 等于它，跑完归零。

一个时刻只再跑一次。再跑还没开始、下一个时刻就先开始了的话，就放弃再跑，记一条 `cronjob gave up a round cut short`。再跑的这一轮盖过了下一个时刻的话，那个时刻被跳过，记 `cronjob skipped instants`。所以定时任务要写成跑两遍也没问题。

换成直接杀进程，就是崩溃这条路：

```bash
until P=$(holder cron:slow "AND unfinished_slot_ms = slot_ms"); do sleep 1; done
kubectl -n $NS exec "$P" -c cluster -- pkill -KILL -x cluster
sleep 45
kubectl -n $NS get pods -l app.kubernetes.io/name=cluster
logs '.logger == "cronjob" and .name == "slow" and .trace_id != null' | jq -c '{at, msg, reason, rerun, instance}' | tail -3
```

进程没机会交还租约，也不留 `cronjob interrupted`；容器随即重启，`RESTARTS` 加一。租约要等到期（最后一次续期后 15 秒），再由某个副本查到，为同一个时刻再跑一轮，前后不超过约 30 秒。再跑它的也可能正是那个 Pod 重启后的新进程。租约到期之前轮到的时刻谁也领不到，会被跳过，再跑的那一轮结束时记 `cronjob skipped instants`，并把这个时刻记进租约表，之后启动的副本也不会补跑它。

`kubectl delete pod --force --grace-period=0` 模拟不了崩溃：kubelet 照样先给进程发 SIGTERM，进程会正常停机、交还租约。要走崩溃这条路，只能像上面这样直接杀进程。

#### 1.3 认领那一下失败，时刻不能丢

```bash
# 在一个 tick 时刻（每 10 秒）前后把租约表移走 4 秒。
sleep $(python3 -c 'import time;print(max(0.2, 9 - (time.time() % 10)))')
echo "RENAME TABLE gst_leases TO gst_leases_hidden" | sqlv
sleep 4
echo "RENAME TABLE gst_leases_hidden TO gst_leases" | sqlv
sleep 12
logs '.logger == "cronjob" and .name == "tick"' | jq -c '{ts, level, msg, at}' | tail -8
```

窗口里的那个时刻必须照样跑完：日志里先是每个副本一条 `cronjob could not claim its instant, trying again`，每 2 秒再试一次，表放回来之后出现这个时刻的 `finished cronjob`。认领是这一轮唯一的机会——没人领过的时刻只在「还没有更晚的轮次记下它」之前才补得回来——所以第一次失败就放弃等于整轮丢掉。

#### 1.4 一轮跑过下一个时刻，要当场说

```bash
kubectl -n $NS patch configmap cluster --type merge -p '{"data":{"JOBS_SLOW_SECONDS":"40"}}'
kubectl -n $NS rollout restart deployment/cluster
kubectl -n $NS rollout status deployment/cluster --timeout=300s
sleep 100
logs '.logger == "cronjob" and .name == "slow"' | jq -c '{ts, msg, at, instant, overrun, skipped}' | tail -6
kubectl -n $NS patch configmap cluster --type merge -p '{"data":{"JOBS_SLOW_SECONDS":"20"}}'
kubectl -n $NS rollout restart deployment/cluster
```

40 秒的一轮跨过了 30 秒的下一个时刻：那个时刻到点时就有一条 `cronjob round is still running at its next instant`，带 `overrun`（跑过了几个时刻）；轮次结束后再记一条 `cronjob skipped instants`。跑超时的那一轮把这个任务的租约一直占着，全部署都不会有第二个副本接上，所以它必须在还卡着的时候就出声，而不是等它返回——万一它永远不返回。

#### 1.5 整个部署停机：只补最近一个时刻

```bash
kubectl -n $NS scale deployment/cluster --replicas=0
kubectl -n $NS wait --for=delete pod -l app.kubernetes.io/name=cluster --timeout=150s
sleep 45
kubectl -n $NS scale deployment/cluster --replicas=3
```

停机期间错过的调度时刻没人领。三个副本一起启动，每个共享任务只由一个副本补跑最近一个时刻，日志带 `"catch_up":true`；更早的时刻不补。补跑的 `slow` 同样要跑 20 秒，盖过了下一个时刻的话，那个时刻被跳过，记 `cronjob skipped instants`；跳过的时刻记在租约表里，之后再有副本启动也不会补它。

检验这一点，要让补跑的 `slow` 一定盖过下一个时刻，再赶在下下个时刻之前启动一个副本。`slow` 的时刻落在每分钟的 0 秒和 30 秒，所以等秒数除以 30 余 10～13 时再恢复：

```bash
kubectl -n $NS scale deployment/cluster --replicas=0
kubectl -n $NS wait --for=delete pod -l app.kubernetes.io/name=cluster --timeout=150s
sleep 35
until s=$(( $(date +%s) % 30 )) && [ "$s" -ge 10 ] && [ "$s" -lt 14 ]; do sleep 0.3; done
SINCE=$(date -u +%Y-%m-%dT%H:%M:%S); UP_MS=$(( $(date +%s) * 1000 ))
kubectl -n $NS scale deployment/cluster --replicas=3
# 补跑的一轮跑完时，把 slot_ms 记到它盖过的时刻，那个时刻晚于恢复的时刻。
until SKIPPED=$(echo "SELECT slot_ms FROM gst_leases WHERE name = 'cron:slow' AND unfinished_slot_ms = 0 AND slot_ms > $UP_MS" | sqlv) && [ -n "$SKIPPED" ]; do sleep 1; done
kubectl -n $NS scale deployment/cluster --replicas=4
jq -rn --argjson ms "$SKIPPED" '"on record: \($ms / 1000 | todate)"'
sleep 40
logs ".name == \"slow\" and .ts >= \"$SINCE\" and (.trace_id != null or .msg == \"cronjob skipped instants\")" | jq -c '{msg, at, catch_up, after, instance}'
kubectl -n $NS scale deployment/cluster --replicas=3
```

补跑的那一轮跑完时，记下它盖过的时刻：`on record` 打出的就是这个时刻，日志里 `cronjob skipped instants` 的 `after` 是补跑的时刻，被跳过的是它 30 秒之后那个。第 4 个副本在下一个时刻之前启动，它不补跑被跳过的时刻：日志里只有最初那一次 `"catch_up":true`，被跳过的时刻没有任何一轮。日志里没有 `cronjob skipped instants` 的话，是副本起得太快、补跑没盖过下一个时刻，这次检验不算数，重做一遍。

### 二、选主

#### 2.1 接手：优雅停机与崩溃

```bash
P=$(holder leader:counter)
kubectl -n $NS delete pod "$P"
until N=$(holder leader:counter) && [ "$N" != "$P" ]; do sleep 0.5; done; echo "new leader: $N"
```

只有一个副本记着 `elected leader`，计数器每秒加一。删掉 leader 所在的 Pod，它停机时主动交还租约，最多约 6 秒另一个副本当选，计数器从库里的最后一个数字接着加；Deployment 随后补一个新 Pod，回到候选状态。

把 `delete pod` 换成 `kubectl -n $NS exec "$P" -c cluster -- pkill -KILL -x cluster`，就是崩溃：没有交还这一步，要等租约到期再加一次竞选，最多约 21 秒接手。两种情况做完都跑一遍「核对」，计数器的各任首尾相接、互不交错。

#### 2.2 冻住的旧 leader 写不进去

```bash
P=$(holder leader:counter)
kubectl -n $NS exec "$P" -c cluster -- pkill -STOP -x cluster
sleep 20
holder leader:counter      # 已经换成别的 Pod
kubectl -n $NS exec "$P" -c cluster -- pkill -CONT -x cluster
kubectl -n $NS logs "$P" -c cluster | grep '"logger":"leader"' | tail -3
```

冻住超过 15 秒，租约在数据库里到期，别的副本当选。旧 leader 恢复时，本地截止时间早就过了，它的 ctx 立刻结束，这一任记 `leader stepped down`，`reason: lease lost`。就算它抢在发现之前又发出一个事务，事务的第一条语句也会核对租约，发现租约不是自己的，整个事务一条都不执行；这时这一任记成 `leader stepped down with error`，`reason: work returned`，错误里是 `lease lost`。不管是哪种情况，跑「核对」都看不到两任交错写。

#### 2.3 工作自己返回：名字交还，几秒后重新竞选

```bash
P=$(holder leader:counter)
kubectl -n $NS exec "$P" -c cluster -- curl -s -A "$UA" -b "session_id=$SESSION" -X POST localhost:8080/api/step-downs; echo
sleep 12
logs '.logger == "leader"' | jq -c '{ts, msg, reason, err, instance}' | tail -4
holder leader:counter
```

`/api/step-downs` 让这个副本的 leader 工作返回一个自己的错误——不是 ctx 结束。框架把这当成「这一任结束了」：日志记 `leader stepped down with error`（`reason: work returned`，错误是 `the leader work was asked to step down`），名字立刻交还，5～6 秒后重新竞选，可能还是这个副本当选，也可能换一个。计数器不会断号：新的一任从库里最后一个数字接着写。

工作在 ctx 结束前返回 nil 也一样算这一任结束，只是日志里不带错误——所以 leader 工作要么一直跑到 ctx 结束，要么明确报错，不要静悄悄返回。

### 三、锁

#### 3.1 同一件事同一时刻只做一次

```bash
P1=$(pods | sed -n 1p)
P2=$(pods | sed -n 2p)
rebuild() { kubectl -n $NS exec "$1" -c cluster -- curl -s -A "$UA" -b "session_id=$SESSION" -w ' HTTP=%{http_code}\n' -X POST localhost:8080/api/rebuilds -H 'content-type: application/json' -d "{\"seconds\":$2}"; }
rebuild "$P1" 5 &
rebuild "$P2" 5
wait $!
```

一个返回 200，并带执行它的 `replica`；另一个立刻返回 409 "a rebuild is already running"，不排队。5 秒后再发，就又能跑了。

持锁的进程崩溃：在 `$P1` 上跑 10 秒的重建，跑到一半 `pkill -KILL` 它。紧接着在 `$P2` 上再发，仍然是 409，因为租约还没到期；约 15 秒后再发就是 200。崩溃的那次运行在 `/api/runs` 里没有 `ended_at`。

持锁的进程被冻住：跑重建时 `pkill -STOP` 冻住它，超过 15 秒后，别的 Pod 就能拿到锁跑完。被冻住的进程恢复后，那次运行没有 `ended_at`，它那次请求也早过了服务端给一个请求的时限（`server.write_timeout`，默认 15 秒）：访问日志里它的状态是 504，controller 那一路记一条 ERROR `service operation failed`，原因是 "the rebuild did not finish"。冻得不久、还在写出答复的余量里（时限再加十分之一）的，客户端收到 504 "request timeout"；冻得更久的，客户端收不到响应，只在服务端的日志里看得到。

#### 3.2 事务里拿锁：直接拒

```bash
P=$(pods | sed -n 1p)
kubectl -n $NS exec "$P" -c cluster -- curl -s -A "$UA" -b "session_id=$SESSION" -w ' HTTP=%{http_code}\n' -X POST localhost:8080/api/rebuilds -H 'content-type: application/json' -d '{"seconds":1,"in_transaction":true}'
```

返回 400 "a lock cannot be taken inside a transaction"，而且那次重建一步都没跑（`/api/runs` 里不会多出记录）。原因是顺序反了：锁在工作返回时就交还，而那时外层事务还没提交，下一个拿到锁的副本会在这个副本尚未写入的数据上开工。正确写法是先拿锁，再在工作里开事务。

### 四、租约与数据库

#### 4.1 数据库卡住 25 秒

用全局读锁把所有写入卡住：

```bash
kubectl -n $NS exec mysql-0 -c mysql -- sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot -e "FLUSH TABLES WITH READ LOCK; SELECT SLEEP(25); UNLOCK TABLES;"'
```

续期语句一条条超时，记 `lease renewal failed`。连续 10 秒续不上，各持有者自己停手：leader 记 `leader stepped down`（`reason: lease lost`），正在跑的定时任务记 `cronjob interrupted`（`reason: lease lost`）。读锁一放开，各项工作按规则恢复：被打断的一轮再跑一次（或者因为下一个时刻已经开始而放弃），新的 leader 当选。整个过程没有一个副本重启。

#### 4.2 mysqld 重启

```bash
kubectl -n $NS exec mysql-0 -c mysql -- sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysqladmin -uroot shutdown'
```

mysqld 一退出，容器跟着重启，这条命令就以 `command terminated with exit code 137` 结束，这是正常的。日志里会有 `Server shutdown in progress`、`invalid connection`、`connection refused` 这些真实的数据库错误。leader 的事务如果在核对租约时断了连接，这一任记 `leader stepped down with error`，然后重新竞选；数据库回来之后，等租约到期就有新 leader。应用副本同样不重启。两个场景做完都跑一遍「核对」。

#### 4.3 租约丢了要说明为什么

```bash
until P=$(holder cron:slow "AND unfinished_slot_ms = slot_ms AND unfinished_slot_ms <> 0"); do sleep 1; done
kubectl -n $NS exec "$P" -c cluster -- pkill -STOP -x cluster
sleep 20
kubectl -n $NS exec "$P" -c cluster -- pkill -CONT -x cluster
sleep 8
kubectl -n $NS logs "$P" -c cluster --since=60s | jq -r 'select(.msg == "lease lost") | .reason'
```

被冻住的进程恢复后必须说出是哪一种丢法：`no renewal of "cron:slow" succeeded within 10s of the last one`（自己被卡住，或者数据库不可达），而不是只说丢了。另一种丢法是名字被别人抢走（`the lease ... is no longer this holder's`），两者要采取的行动不同。

### 五、复制缓存

这一组三步连着做，用的是同一套小工具。缓存只在进程内存里，没有共享存储层，所以「读」只读被问的那个副本自己那份——某个副本没收到事件，这里就看得出来。

```bash
cput() { kubectl -n $NS exec "$1" -c cluster -- curl -s -A "$UA" -b "session_id=$SESSION" -X POST localhost:8080/api/cache_entries -H 'content-type: application/json' -d "{\"key\":\"$2\",\"value\":\"$3\"}"; echo; }
cget() { kubectl -n $NS exec "$1" -c cluster -- curl -s -A "$UA" -b "session_id=$SESSION" "localhost:8080/api/cache_entries/$2"; echo; }
cdel() { kubectl -n $NS exec "$1" -c cluster -- curl -s -A "$UA" -b "session_id=$SESSION" -X DELETE "localhost:8080/api/cache_entries/$2"; echo; }
```

#### 5.1 写进去、删掉，其余副本都跟上

```bash
P1=$(pods | sed -n 1p)
cput "$P1" color blue
sleep 2
for p in $(pods); do cget "$p" color; done
cdel "$P1" color
sleep 2
for p in $(pods); do cget "$p" color; done
```

第一轮每个副本都回 `"found":true,"value":"blue"`，`replica` 各不相同——写只发生在 `$P1`，其余两个是从 Kafka 事件里应用的。删除之后第二轮每个副本都回 `"found":false`。

#### 5.2 新起的副本不是聋的

```bash
kubectl -n $NS scale deployment/cluster --replicas=4
kubectl -n $NS rollout status deployment/cluster --timeout=300s
NEW=$(kubectl -n $NS get pods -l app.kubernetes.io/name=cluster --sort-by=.metadata.creationTimestamp -o jsonpath='{.items[-1].metadata.name}')
# 等新副本的缓存入组：这一行出现就是入组完成。
until kubectl -n $NS logs "$NEW" -c cluster | grep -q 'new group session begun'; do sleep 1; done
OLD=$(pods | grep -v "^$NEW$" | sed -n 1p)
cput "$OLD" fresh-key fresh-value
sleep 2
cget "$NEW" fresh-key
kubectl -n $NS scale deployment/cluster --replicas=3
```

新副本必须回 `"found":true`。要点在于「打开缓存」这个调用本身会等到消费组把分区分给它才返回（最多 5 秒）：消费者从主题末尾开始读，分配之前发布的事件位移比起点还早，永远补不回来，而消费组首次再均衡默认就要等 3 秒。所以拿到缓存句柄的代码一定不是聋的——区别只在这 3 秒等在哪里。示例用启动组件提前打开，等待就发生在启动阶段（和监听并行，不阻塞就绪）；不提前打开的项目，这次等待会落在第一个用到缓存的请求上。

#### 5.3 Kafka 断掉：各写各的，恢复后自己接上

```bash
kubectl -n $NS scale statefulset/kafka --replicas=0
P1=$(pods | sed -n 1p); P2=$(pods | sed -n 2p)
cput "$P1" split-key from-p1
sleep 3
cget "$P2" split-key
# 断网期间的日志：每 30 秒最多一条，带上这段时间里失败了多少次。
kubectl -n $NS logs "$P2" -c cluster --since=60s | grep -c 'failed to fetch from kafka'
kubectl -n $NS scale statefulset/kafka --replicas=1
kubectl -n $NS rollout status statefulset/kafka --timeout=300s
sleep 40
cput "$P1" rejoined-key after-kafka
sleep 4
cget "$P2" rejoined-key
cget "$P2" split-key
logs '.logger == "dcache" and (.msg | test("unknown to the cluster|recovered"))'
```

Kafka 不在时：`$P1` 自己读得到 `split-key`，`$P2` 读不到——广播是尽力而为的，投递不了就丢。这段时间里失败的拉取每 30 秒最多记一条，日志里的 `failed_polls` 是这期间失败的次数；没有这个限速的话，拉取一失败就立刻返回，一秒能刷几十条。

Kafka 回来以后（这里的 broker 用临时卷，Pod 删掉数据就没了，回来时主题是重建的、ID 变了），副本自己就能接上：日志里先出现一条 `the cache topic is unknown to the cluster, consuming it anew`，紧接着 `fetching from kafka recovered`，之后新写的 `rejoined-key` 照常传播，实测二三十秒内恢复。断网期间丢掉的 `split-key` 不会补，到期之前 `$P2` 一直读不到它——缓存的每一项都必须能从数据源重建，这是包文档里写明的取舍。

**这里验不到的**：两个副本时钟不一致时谁的写入算数。同一节点上的 Pod 共用宿主机时钟，要让单个 Pod 的时钟偏掉得给容器 `CAP_SYS_TIME` 或塞假时钟，这个示例不上这类工具。框架里那条规则（一次写入的时间戳不会低于本副本已经应用过的最大值，否则对端会把它当过期丢掉）由 `dcache` 包的单元测试钉着。

### 六、启动与部署

#### 6.1 多副本同时对空库建表

```bash
kubectl -n $NS scale deployment/cluster --replicas=0
kubectl -n $NS wait --for=delete pod -l app.kubernetes.io/name=cluster --timeout=150s
kubectl -n $NS exec -i mysql-0 -c mysql -- sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" exec mysql -uroot -e "DROP DATABASE cluster; CREATE DATABASE cluster"'
SINCE=$(date -u +%Y-%m-%dT%H:%M:%S)
kubectl -n $NS scale deployment/cluster --replicas=3
kubectl -n $NS rollout status deployment/cluster --timeout=300s
echo "SHOW TABLES" | sqlv
logs ".ts >= \"$SINCE\" and .msg == \"database table ready\"" | jq -r '[.instance, .model] | @tsv' | sort | uniq -c | sort -rn | head
```

三个副本对着同一个空库一起启动，谁也没崩：框架用数据库自己的锁（MySQL `GET_LOCK`）让它们轮流准备表，后到的副本看到表已经在，只补差异。`SHOW TABLES` 里每张表只有一张，`database table ready` 每个副本每张表各记一条——三个副本都记，说明后到的两个确实检查过，而不是跳过了。表少的时候轮流得很快，看不到等锁的日志；表多、播种慢的项目里，排在后面的副本会记 `still waiting for the startup lock held by another process`。

#### 6.2 连接池只有一条连接，启动就得失败

```bash
kubectl -n $NS patch configmap cluster --type merge -p '{"data":{"DATABASE_MAX_OPEN_CONNS":"1"}}'
kubectl -n $NS rollout restart deployment/cluster
sleep 45
kubectl -n $NS get pods -l app.kubernetes.io/name=cluster
kubectl -n $NS logs -l app.kubernetes.io/name=cluster -c cluster --tail=40 | grep max_open_conns
kubectl -n $NS patch configmap cluster --type merge -p '{"data":{"DATABASE_MAX_OPEN_CONNS":null}}'
kubectl -n $NS rollout restart deployment/cluster
```

新副本必须起不来，并且说清楚：`the migrate lock needs a connection of its own: raise database.max_open_conns to at least 2`。启动锁要占一条连接，池子只有一条就锁不住；这时候照常启动的话，所有副本会同时建表、同时播种，而日志里一个字都不会提。

#### 6.3 优雅停机：先摘流量再关

```bash
kubectl -n $NS rollout status deployment/cluster
P=$(pods | sed -n 1p)
IP=$(kubectl -n $NS get pod "$P" -o jsonpath='{.status.podIP}')
kubectl -n $NS delete pod "$P" --wait=false
for i in $(seq 1 12); do
  kubectl -n $NS exec "$P" -c cluster -- curl -s -o /dev/null -w '%{http_code}\n' localhost:8080/-/readyz 2>/dev/null || break
  kubectl -n $NS get endpointslices -l kubernetes.io/service-name=cluster -o json \
    | jq -c --arg ip "$IP" '.items[].endpoints[]? | select(.addresses | index($ip)) | .conditions'
  sleep 0.5
done
```

删 Pod 的那一刻，EndpointSlice 里这个地址就被标成 `ready: false`、`terminating: true`：地址还在，但 Service 不再往它上面转发新请求；就绪探针失败后（这里最多 2 秒），`serving` 也变成 `false`。进程收到 SIGTERM，`/-/readyz` 立刻变成 503；`SERVER_SHUTDOWN_DELAY`（这里是 5 秒）过后两个监听一起关闭（HTTP 与 gRPC 同时排空），给沿途的负载均衡留出发现它下线的时间。正在跑的一轮任务在收到 SIGTERM 时就被取消，返回后交还租约，进程才退出。

框架停机最长是：5 秒排空，加最多 30 秒等 HTTP 与 gRPC 的在途请求（两个监听同时排空；在途的 gRPC 流在停机开始时就以 Unavailable 结束，不占这 30 秒），加最多 30 秒等在途任务；开了链路追踪和调试端点（pprof、statsviz）的部署，关闭它们再各加最多 5 秒，合计 80 秒。所以 `terminationGracePeriodSeconds` 设成 90 秒，盖过最坏情况。示例里的任务几秒就返回，实际停机要短得多。

#### 6.4 催一把：第二个信号

```bash
kubectl -n $NS patch configmap cluster --type merge -p '{"data":{"SERVER_SHUTDOWN_DELAY":"60s"}}'
kubectl -n $NS rollout restart deployment/cluster
kubectl -n $NS rollout status deployment/cluster --timeout=300s
P=$(pods | sed -n 1p)
kubectl -n $NS delete pod "$P" --wait=false
sleep 3
kubectl -n $NS exec "$P" -c cluster -- pkill -TERM -x cluster
time kubectl -n $NS wait --for=delete pod/"$P" --timeout=120s
kubectl -n $NS patch configmap cluster --type merge -p '{"data":{"SERVER_SHUTDOWN_DELAY":"5s"}}'
kubectl -n $NS rollout restart deployment/cluster
kubectl -n $NS rollout status deployment/cluster --timeout=300s
```

把排空窗口调到 60 秒，是为了看清第二个信号做了什么。删 Pod 送来第一个 SIGTERM，进程摘掉流量，开始等这 60 秒；第二个 SIGTERM 把剩下的等待全部丢掉——排空窗口、在途请求、组件自己的工作——进程当场退出，`wait --for=delete` 几秒就返回，而不是一分多钟。日志里 `draining before shutdown` 之后紧跟着 `shutdown hurried by a second signal` 和 `drain cut short`。

催停机不算失败：退出码和干净停机一样，容器的结束原因还是 Completed。

框架接管的信号只有 SIGINT 和 SIGTERM 这两个编排器会送的。SIGQUIT 留给 Go 运行时：`pkill -QUIT -x cluster` 打印全部 goroutine 的栈再退出，是看一个卡住的进程卡在哪的办法，框架接管了它就没了。

#### 6.5 滚动更新：工作不断

```bash
kubectl -n $NS rollout restart deployment/cluster
kubectl -n $NS rollout status deployment/cluster
```

Deployment 的滚动策略是 `maxSurge: 1`、`maxUnavailable: 0`：新 Pod 就绪之后才停旧 Pod，全程保持三个副本在服务。`tick` 每 10 秒照常一轮；leader 随着旧 Pod 停机在副本之间接力；被停机打断的 `slow` 由别的副本再跑一次。其余副本一直在领时刻，新起的副本没有要补跑的，日志里不该出现 `"catch_up":true`。PodDisruptionBudget 管不到滚动更新，它限制的是节点排空（drain）这类主动驱逐，保证那种时候至少留两个副本。端口转发连着的 Pod 被替换时会断开，重新开一个即可。

#### 6.6 少了依赖，启动就得失败

```bash
kubectl -n $NS patch configmap cluster --type merge -p '{"data":{"REDIS_ENABLED":"false"}}'
kubectl -n $NS rollout restart deployment/cluster
sleep 20; kubectl -n $NS get pods -l app.kubernetes.io/name=cluster --sort-by=.metadata.creationTimestamp
kubectl -n $NS logs "$(kubectl -n $NS get pods -l app.kubernetes.io/name=cluster --sort-by=.metadata.creationTimestamp -o jsonpath='{.items[-1].metadata.name}')" -c cluster | grep -o 'module iam requires redis[^"]*' | head -1
kubectl -n $NS get deployment cluster
kubectl -n $NS patch configmap cluster --type merge -p '{"data":{"REDIS_ENABLED":"true"}}'
kubectl -n $NS rollout restart deployment/cluster
kubectl -n $NS rollout status deployment/cluster --timeout=300s
```

iam 模块把会话放在 Redis 里，Redis 没开它就没法认证任何人，所以注册时直接拒绝启动：新起的副本在日志里留一行 `module iam requires redis: set REDIS_ENABLED=true or the redis.enabled config key` 就退出，`CrashLoopBackOff`。滚动更新卡在第一个新副本上，三个旧副本照常服务，`kubectl get deployment` 里 `AVAILABLE` 一直是 3：配置错了只会挡住发布，不会放倒在跑的。改回来再滚一次就好。

### 七、gRPC 与认证

声明了 `GRPC()` 的模型在 8081 端口上以 gRPC 提供同样的动作，业务代码只有 `service/` 那一份；iam 模块的会话检查在两个监听上各挂一次，同一个会话两边都认。下面每个场景都指名副本：`pods` 列出的前三个记为 A、B、C，会话在 A 上登录。

```bash
A=$(pods | sed -n 1p); B=$(pods | sed -n 2p); C=$(pods | sed -n 3p)
login "$A"
```

#### 7.1 在哪个副本登录都算数

```bash
rpc "$B" localhost:8081 list
rpc "$B" -v -d '{"flag":{"name":"dark_mode","on":true}}' localhost:8081 cluster.FlagService/CreateFlag | grep -E 'x-served-by|"name"|"percent"'
kubectl -n $NS exec "$C" -c cluster -- grpcurl -plaintext -d '{"flag":{"name":"night_mode"}}' localhost:8081 cluster.FlagService/CreateFlag
```

`list` 靠反射列出六个业务服务，外加框架自带的健康服务和反射服务。会话是在 A 上登录的，B 照样认：它答 `x-served-by: <B>:8080`，开关的 `percent` 是 100，Create 钩子在 gRPC 这条路上一样跑。C 上不带会话的那次被拒，`Unauthenticated: no session`；会话检查在业务代码之前，service 根本没被调用。带会话但没有角色的用户会在下一道被拒，`PermissionDenied: permission denied`，见第八组。

#### 7.2 一张表、两种传输、三个副本

```bash
rpc "$C" -d '{"filters":[{"field":"name","values":["dark_mode"]}]}' localhost:8081 cluster.FlagService/ListFlag
api '/api/flags?name=dark_mode' | jq '.data.items[0]'
ID=$(rpc "$C" -d '{"filters":[{"field":"name","values":["dark_mode"]}]}' localhost:8081 cluster.FlagService/ListFlag | jq -r '.items[0].id')
rpc "$A" -d "{\"id\":\"$ID\",\"flag\":{\"percent\":10},\"update_mask\":{\"paths\":[\"percent\"]}}" localhost:8081 cluster.FlagService/PatchFlag
rpc "$A" -d "{\"id\":\"$ID\",\"flag\":{\"percent\":10}}" localhost:8081 cluster.FlagService/PatchFlag
rpc "$C" -d "{\"id\":\"$ID\"}" localhost:8081 cluster.FlagService/DeleteFlag
rpc "$B" -d "{\"id\":\"$ID\"}" localhost:8081 cluster.FlagService/GetFlag
```

B 上建的开关，C 上经 gRPC、随便哪个副本经 HTTP 都读得到同一行，`created_by` 是 root。gRPC 的列表请求就是 HTTP 的查询串换了个形状：`filters` 里的 `field`、`op`、`values` 对应 `field[op]=value`，`sort_by`、`page`、`size` 对应 `_sort_by`、`_page`、`_size`。Patch 只改 `update_mask` 点名的字段，`on` 还是 true；不给 mask 直接拒绝，`InvalidArgument: update_mask must name at least one field`。C 上删掉之后 B 上再取，`NotFound`。

#### 7.3 复制缓存走流

```bash
printf '%s\n' '{"payload":{"key":"greeting","value":"hello"}}' '{"payload":{"key":"farewell","value":"bye"}}' | rpc "$A" -d @ localhost:8081 cluster.CacheEntryService/LoadCacheEntry
sleep 2
rpc "$B" -d '{"id":"greeting"}' localhost:8081 cluster.CacheEntryService/GetCacheEntry
printf '%s\n' '{"payload":{"key":"farewell"}}' '{"payload":{"key":"unknown"}}' | rpc "$C" -d @ localhost:8081 cluster.CacheEntryService/ExchangeCacheEntry
rpc "$B" -d '{"id":"greeting"}' localhost:8081 cluster.CacheEntryService/DeleteCacheEntry
sleep 2
rpc "$A" -d '{"id":"greeting"}' localhost:8081 cluster.CacheEntryService/GetCacheEntry
```

客户端流一次灌两条，A 答 `count: 2`；两秒后 B 的本地存储里已经有了 `greeting`，C 的双向流每问一个键答一条，`farewell` 有、`unknown` 没有（没有 `found`）。B 上删掉，A 上也没了：走 gRPC 写进去的条目和走 HTTP 的一样在副本之间传播。

#### 7.4 锁和 leader 也认 gRPC

```bash
rpc "$A" -d '{"payload":{"seconds":3}}' localhost:8081 cluster.RebuildService/CreateRebuild & W=$!
rpc "$B" -d '{"payload":{"seconds":3}}' localhost:8081 cluster.RebuildService/CreateRebuild
wait $W
rpc "$C" -d '{"filters":[{"field":"kind","values":["lock"]}],"sort_by":["created_at desc"]}' localhost:8081 cluster.RunService/ListRun | jq '.items[0], .total'
L=$(holder leader:counter); rpc "$L" -d '{}' localhost:8081 cluster.StepDownService/CreateStepDown
sleep 8; holder leader:counter
```

A、B 同时抢同一把锁，一个跑了，另一个当场被拒：HTTP 上的 409 在 gRPC 上是 `Aborted: a rebuild is already running`，controller 日志里同样一条 INFO。跑完的那次在 `runs` 里记着是哪个副本、`ended_at` 已填。正持有 `leader:counter` 的副本收到 `CreateStepDown` 答 `asked: true`，几秒后租约到了别的副本手里。

#### 7.5 流被滚动更新切断，换个副本接着读

```bash
kubectl -n $NS exec "$A" -c cluster -- grpcurl -plaintext -H "authorization: Bearer $SESSION" -d '{"payload":{"after":0}}' localhost:8081 cluster.CounterStepService/WatchCounterStep > watch.out & W=$!
sleep 3; kubectl -n $NS rollout restart deployment/cluster; wait $W
grep '"seq"' watch.out | tail -1; grep -E 'Code|Message' watch.out
kubectl -n $NS rollout status deployment/cluster --timeout=240s
LAST=$(grep '"seq"' watch.out | tail -1 | tr -dc '0-9')
rpc "$(pods | sed -n 1p)" -max-time 3 -v -d "{\"payload\":{\"after\":$LAST}}" localhost:8081 cluster.CounterStepService/WatchCounterStep | grep -E 'x-served-by|"seq"|"replica"'
```

流从 A 上一个数字一个数字地推，滚动更新停掉 A 时流以 `Unavailable` 结束，消息是 `the server is shutting down`：停机时框架先让健康服务说 NOT_SERVING，延迟过后关监听、结束在途的流并等一元调用排空。客户端拿上次看到的数字向任意一个新副本要 `after` 之后的，紧接着的数字就来了，`replica` 里写的是此刻的 leader，`x-served-by` 写的是答话的副本，两者不必是同一个。

#### 7.6 停机时健康服务先说 NOT_SERVING

```bash
P1=$(pods | sed -n 1p)
kubectl -n $NS exec "$P1" -c cluster -- grpcurl -plaintext localhost:8081 grpc.health.v1.Health/Check
kubectl -n $NS exec "$P1" -c cluster -- grpcurl -plaintext -d '{"service":"cluster.FlagService"}' localhost:8081 grpc.health.v1.Health/Check
kubectl -n $NS delete pod "$P1" --wait=false
for i in 1 2 3 4 5 6 7 8; do sleep 0.6; kubectl -n $NS exec "$P1" -c cluster -- grpcurl -plaintext -max-time 1 localhost:8081 grpc.health.v1.Health/Check 2>&1 | tr -d ' \n'; echo; done
kubectl -n $NS rollout status deployment/cluster --timeout=240s
```

删 Pod 之前答 `SERVING`：不指名问的是整个进程，指名 `cluster.FlagService` 问的是这一个服务，监听上的每个服务都能这样问，没有的服务名答 `NotFound`。进程一收到 SIGTERM 就都答 `NOT_SERVING`，和 `/-/readyz` 变 503 是同一个时刻，`SERVER_SHUTDOWN_DELAY` 的 5 秒里一直如此，之后监听关闭、连接被拒。拿健康服务做探针（Kubernetes 的 gRPC 探针在 `service` 里指名一个服务）或让客户端自己检查，都能在监听关闭之前把流量挪开。

#### 7.7 集群内的地址

```bash
P1=$(pods | sed -n 1p)
kubectl -n $NS exec "$P1" -c cluster -- getent hosts cluster-grpc
for i in 1 2 3 4 5 6; do rpc "$P1" -v -d '{"size":1}' cluster-grpc:8081 cluster.FlagService/ListFlag 2>&1 | grep x-served-by; done | sort | uniq -c
```

`cluster-grpc` 是 headless Service，解析出来就是三个 Pod 的地址，六次连接落在了不同的副本上。集群内的 gRPC 客户端要走这个名字：一条 gRPC 连接是长连接，经 ClusterIP 的 `cluster` 连上哪个副本就一直是它；用 grpc-go 的客户端连 `dns:///cluster-grpc.gst-cluster.svc:8081` 并配上 `round_robin`，每个调用才会轮到不同的副本。

#### 7.8 会话在 Redis 里：重启还在，重建就没了

```bash
A=$(pods | sed -n 1p); login "$A"
rpc "$A" -d '{"flag":{"name":"beta_banner"}}' localhost:8081 cluster.FlagService/CreateFlag | grep name
kubectl -n $NS exec redis-0 -- redis-cli shutdown
for i in 1 2 3 4 5 6; do sleep 0.5; rpc "$A" -d '{"size":1}' localhost:8081 cluster.FlagService/ListFlag 2>&1 | grep -E 'Code|total'; done
kubectl -n $NS delete pod redis-0; kubectl -n $NS rollout status statefulset/redis --timeout=120s
rpc "$A" -d '{"size":1}' localhost:8081 cluster.FlagService/ListFlag
login "$A"; rpc "$A" -d '{"size":1}' localhost:8081 cluster.FlagService/ListFlag | grep total
```

`shutdown` 让 Redis 落盘后退出，容器一两秒内重启，六次探测里落在这个窗口的那一两次答 `Internal: failed to load session`，日志里 WARN `failed to load iam session` 的 `error` 说明是 Redis 连不上（`lookup redis ... no such host`，Pod 没就绪时 headless 名字解析不到）——会话存储不可达是服务端的故障，答的是 5xx 而不是 401，会话原样留着等存储回来；重启快得没被探测碰上也正常。Redis 回来后原会话照用，数据落过盘。删掉 `redis-0` 则临时卷一起没了，会话也没了，再调就是 `Unauthenticated`，重新登录即可：会话丢失只是一次登录的事，副本自己不受影响。

### 八、权限变更在副本间传播

authz 模块把角色、绑定和由它们算出的策略存在主库里，判定却在每个副本自己的内存里做：一个副本写下的变更，其余副本最晚在下一次重载时看到，重载一分钟一次。root 在 A 上给新用户 dave 建角色和绑定，dave 在 B、C 上调接口，看放行什么时候到；root 再删绑定，看拒绝什么时候到。前三个副本记为 A、B、C，这一组的调用都指名副本：

```bash
A=$(pods | sed -n 1p); B=$(pods | sed -n 2p); C=$(pods | sed -n 3p)
# on POD 路径 [curl 参数...]：在 POD 上调它自己的 HTTP 接口，带上 $SESSION；code 只打印状态码。
on() { local pod=$1 path=$2; shift 2; kubectl -n $NS exec "$pod" -c cluster -- curl -s -A "$UA" -b "session_id=$SESSION" -H 'content-type: application/json' "localhost:8080$path" "$@"; echo; }
code() { kubectl -n $NS exec "$1" -c cluster -- curl -s -o /dev/null -w '%{http_code}' -A "$UA" -b "session_id=$SESSION" "localhost:8080$2"; }
```

#### 8.1 建用户、角色和绑定，放行一分钟内到齐

```bash
login "$A"; ROOT_SESSION=$SESSION
# 用户和角色重跑时已经在：建不成就从列表里取 id。
DAVE=$(on "$A" /api/iam/admin/users -X POST -d '{"username":"dave","password":"12345678","must_change_password":false}' | jq -r '.data.user.id // empty')
[ -n "$DAVE" ] || DAVE=$(on "$A" '/api/iam/admin/users?username=dave' | jq -r '.data.items[0].id')
MENU=$(on "$A" /api/authz/menus -X POST -d '{"parent_id":"root","label":"Flags","path":"/flags","routes":[{"path":"/api/flags","methods":["GET"]}]}' | jq -r '.data.id')
ROLE=$(on "$A" /api/authz/roles -X POST -d "{\"name\":\"flag_reader\",\"menu_ids\":[\"$MENU\"]}" | jq -r '.data.id // empty')
[ -n "$ROLE" ] || ROLE=$(on "$A" '/api/authz/roles?name=flag_reader' | jq -r '.data.items[0].id')
login "$B" dave 12345678; DAVE_SESSION=$SESSION
for p in $A $B $C; do echo "$p $(code "$p" '/api/flags?_size=1')"; done
SESSION=$ROOT_SESSION
BINDING=$(on "$A" /api/authz/role-bindings -X POST -d "{\"subject_id\":\"$DAVE\",\"role_id\":\"$ROLE\"}" | jq -r '.data.id')
SESSION=$DAVE_SESSION
for i in $(seq 1 14); do echo "$(date +%T) A=$(code "$A" '/api/flags?_size=1') B=$(code "$B" '/api/flags?_size=1') C=$(code "$C" '/api/flags?_size=1')"; sleep 5; done
rpc "$C" -d '{"size":1}' localhost:8081 cluster.FlagService/ListFlag
```

dave 刚登录时三个副本都答 403：会话在，角色没有。绑定在 A 上建好，A 立刻答 200，自己写的变更自己的内存里当场就有；B、C 继续答 403，直到各自下一次重载，最多一分钟（实测 16 秒，看各副本启动的时刻），之后也答 200。经 gRPC 走的是同一份策略：C 放行 HTTP 之后，`ListFlag` 也答开关列表，而不是 `PermissionDenied`。每个副本的 authz 日志记着每次判定，`denied_by: no_role` 变成 `allowed_by: role`：

```bash
kubectl -n $NS logs "$B" -c cluster | jq -c --arg sub "$DAVE" 'select(.logger == "authz" and .sub == $sub) | {ts, eft, allowed_by, denied_by}' | tail -4
```

#### 8.2 收回绑定，拒绝同样一分钟内到齐

```bash
SESSION=$ROOT_SESSION
on "$A" "/api/authz/role-bindings/$BINDING" -X DELETE > /dev/null
SESSION=$DAVE_SESSION
for i in $(seq 1 14); do echo "$(date +%T) A=$(code "$A" '/api/flags?_size=1') B=$(code "$B" '/api/flags?_size=1') C=$(code "$C" '/api/flags?_size=1')"; sleep 5; done
```

A 当场答 403，B、C 最多一分钟后跟上（实测 55 秒和 60 秒）。这一分钟是框架的取舍：策略在内存里判定，每个请求不查库；跨副本的延迟由重载周期封顶，而不是靠副本之间互相通知。要立刻收回，就把会话一起吊销（`DELETE /api/iam/admin/users/:id/sessions`），会话存在 Redis 里，三个副本下一个请求就都看不到它了。

### 九、WebSocket

`Stream` 动作在 HTTP 端口上是一条 WebSocket 连接：握手是一次普通的 GET，会话检查和授权都在升级之前；之后一帧文本是一条 JSON 消息，客户端发一帧 `null` 表示自己发完了。一条连接接在哪个副本上，就一直在哪个副本上。这一组看由此带来的三件事：会话和消息怎么跨副本，同一份业务代码在 gRPC 之外是不是也走得通 WebSocket，副本停机时连接怎么收尾。前三个副本记为 A、B、C，会话在 A 上登录：

```bash
A=$(pods | sed -n 1p); B=$(pods | sed -n 2p); C=$(pods | sed -n 3p)
login "$A"
# ws POD 地址 秒数 [消息...]：在 POD 里用镜像自带的 websocat 连一条 WebSocket 路由，带上会话，最多连这么多秒。
# 每条消息发一帧；收到的每一帧打印一行；服务端关掉连接时，最后一行是它给的关闭码和原因。
# 地址 ws://localhost:8080 是这个副本自己，ws://cluster:8080 是集群内的 Service。
ws() {
  local pod=$1 url=$2 seconds=$3; shift 3
  { [ $# -eq 0 ] || printf '%s\n' "$@"; } \
    | kubectl -n $NS exec -i "$pod" -c cluster -- sh -c 'timeout "$0" websocat -n -v -H="User-Agent: $1" -H="Cookie: session_id=$2" "$3" 2>&1 || true' "$seconds" "$UA" "$SESSION" "$url" \
    | sed -n -E -e '/^\{/p' -e 's/.*close message //p' -e '/WebSocketError/p'
}
```

websocat 的 `-n` 是发完消息后不主动关连接、等服务端来关，`-v` 让它把收到的关闭帧记进日志。日志和消息在 Pod 里就并成一路（`2>&1`），两者的先后才和实际一致；到时间由 `timeout` 结束不算失败（`|| true`）；`sed` 只留下收到的消息和关闭帧那一行。

#### 9.1 在 A 登录、在 A 发通知，B 和 C 上的连接都收到

```bash
ws "$B" ws://localhost:8080/api/notices/watch 6 > watch-b.out & WB=$!
ws "$C" ws://localhost:8080/api/notices/watch 6 > watch-c.out & WC=$!
sleep 2
kubectl -n $NS exec "$A" -c cluster -- curl -s -A "$UA" -b "session_id=$SESSION" -X POST localhost:8080/api/notices -H 'content-type: application/json' -d '{"text":"hello"}'; echo
wait $WB $WC
cat watch-b.out watch-c.out
kubectl -n $NS exec "$B" -c cluster -- curl -s -A "$UA" -w ' HTTP=%{http_code}\n' localhost:8080/api/notices/watch
```

会话是在 A 上登录的，B、C 照样让它握手：会话在 Redis 里，哪个副本都认。通知发在 A 上，A 答 `"watchers":2`，Redis 把它交给了两条连接各自的订阅；B、C 上的连接各收到一行 `{"text":"hello","from":"<A>:8080","replica":"<B>:8080"}`，`from` 是发布它的副本，`replica` 是这条连接所在的副本。框架只管一条连接上的收发，不替项目把消息送到别的副本：要让连在别的副本上的客户端也收到，得像 `service/notice/` 这样，经副本共用的东西（这里是 Redis 频道）送过去。六秒到了 `timeout` 结束 websocat，连接随之断开。最后一条没带会话：握手在升级之前就被会话检查拒掉，答的是普通的 JSON 答复，`"msg":"no session"`，HTTP 401。

#### 9.2 三种流：gRPC 之外也走 WebSocket，业务代码还是那一份

```bash
ws "$A" ws://localhost:8080/api/cache_entries/load 5 '{"key":"greeting","value":"hello"}' '{"key":"farewell","value":"bye"}' null
sleep 2
ws "$C" ws://localhost:8080/api/cache_entries/exchange 5 '{"key":"farewell"}' '{"key":"unknown"}' null
rpc "$B" -d '{"id":"greeting"}' localhost:8081 cluster.CacheEntryService/GetCacheEntry
LAST=$(echo "SELECT MAX(seq) FROM counter_steps" | sqlv)
ws "$B" ws://localhost:8080/api/counter_steps/watch 3 "{\"after\":$LAST}" | grep -o '"seq":[0-9]*'
```

和 7.3、7.5 是同一组流、同一份 `service/` 代码，只换了传输。客户端流：两帧各一个条目，一帧 `null` 表示发完，A 回一帧 `{"replica":"<A>:8080","count":2}` 后正常关闭，`(code 1000, reason "")`。两秒后 C 的双向流每问一个键答一帧，`farewell` 有、`unknown` 没有，收到 `null` 后同样以 1000 关闭；B 上经 gRPC 读 `greeting` 也读得到——经 WebSocket 写进去的条目，和别的写法一样在副本之间传播。服务端流：请求是第一帧，B 从 `$LAST` 之后每秒推一个数字，客户端不走它就一直推，这里三秒后由 `timeout` 结束。

#### 9.3 连接所在的副本停机：收到 1001，换个副本从上次的数字接着读

```bash
IP=$(kubectl -n $NS get pod "$B" -o jsonpath='{.status.podIP}')
LAST=$(echo "SELECT MAX(seq) FROM counter_steps" | sqlv)
ws "$A" "ws://$IP:8080/api/counter_steps/watch" 60 "{\"after\":$LAST}" > watch.out & W=$!
sleep 3; kubectl -n $NS delete pod "$B" --wait=false; wait $W
tail -n 3 watch.out | grep -o -E '"seq":[0-9]*|\(code.*'
LAST=$(grep -o '"seq":[0-9]*' watch.out | tail -1 | tr -dc '0-9')
ws "$A" ws://cluster:8080/api/counter_steps/watch 3 "{\"after\":$LAST}" | grep -o '"seq":[0-9]*'
sleep 2
logs '.logger == "access" and .path == "/api/counter_steps/watch"' | jq -c '{instance, status, close_code}' | tail -2
kubectl -n $NS rollout status deployment/cluster --timeout=240s
```

客户端在 A 里、连的是 B 的 Pod 地址，所以删掉 B 带不走客户端。B 收到 SIGTERM 后先摘流量，`SERVER_SHUTDOWN_DELAY` 的 5 秒里连接照常推数字；5 秒后监听关闭，框架给还开着的 WebSocket 连接发关闭帧，`watch.out` 的最后一行就是它：`(code 1001, reason "the server is shutting down")`。客户端拿最后看到的数字经 Service 重连——Service 已经不往停机中的 B 上转发——连上的是别的副本，紧接着的数字就来了，不重不漏。访问日志里一条连接记一行，`status` 是握手的 101，`close_code` 是连接结束时的关闭码：B 上那条是 1001；重连的那条在另一个 `instance` 上，是 1006，因为三秒后 `timeout` 结束了 websocat，它没发关闭帧就走了。

#### 9.4 流的权限：两个入口认同一条策略

```bash
login "$A"; ROOT_SESSION=$SESSION; N=$(date +%s)
# post 路径 JSON：以当前会话在 A 上 POST。grant 角色名 动作词：建一个只含「动作词 /api/cache_entries/load」的菜单和角色，绑给 erin。
post() { kubectl -n $NS exec "$A" -c cluster -- curl -s -A "$UA" -b "session_id=$SESSION" -X POST "localhost:8080$1" -H 'content-type: application/json' -d "$2"; }
grant() {
  local menu role
  menu=$(post /api/authz/menus "{\"parent_id\":\"root\",\"label\":\"$1\",\"path\":\"/$1\",\"routes\":[{\"path\":\"/api/cache_entries/load\",\"methods\":[\"$2\"]}]}" | jq -r '.data.id')
  role=$(post /api/authz/roles "{\"name\":\"$1\",\"menu_ids\":[\"$menu\"]}" | jq -r '.data.id')
  post /api/authz/role-bindings "{\"subject_id\":\"$ERIN\",\"role_id\":\"$role\"}" > /dev/null
}
# load 键：以当前会话在 A 上经两个入口各开一次「批量写缓存」这条流。
load() {
  ws "$A" ws://localhost:8080/api/cache_entries/load 5 "{\"key\":\"$1-ws\",\"value\":\"v\"}" null
  echo "{\"payload\":{\"key\":\"$1-grpc\",\"value\":\"v\"}}" | rpc "$A" -d @ localhost:8081 cluster.CacheEntryService/LoadCacheEntry 2>&1 | grep -E 'count|Code|Message'
}
ERIN=$(post /api/iam/admin/users "{\"username\":\"erin$N\",\"password\":\"12345678\",\"must_change_password\":false}" | jq -r '.data.user.id')
grant "cache_reader_$N" GET
login "$A" "erin$N" 12345678; load reader
SESSION=$ROOT_SESSION; grant "cache_loader_$N" STREAM
login "$A" "erin$N" 12345678; load loader
SESSION=$ROOT_SESSION
kubectl -n $NS exec "$A" -c cluster -- curl -s -A "$UA" -b "session_id=$SESSION" localhost:8080/api/authz/routes | jq -c '.data.items[] | select(.path == "/api/cache_entries/load")'
```

「批量写缓存」是一条流，HTTP 上握手用的是 GET。第一次 erin 的角色只有「GET /api/cache_entries/load」：两个入口都开不了，WebSocket 握手答 403，gRPC 答 `PermissionDenied`。授权不按握手的 GET 判：一条流在两个入口上都按 `STREAM` 这个词判，只授了 GET 的角色开不了它。第二次补上「STREAM /api/cache_entries/load」：WebSocket 回 `{"replica":"<A>:8080","count":1}` 后正常关闭，gRPC 回 `"count": "1"`，一条策略两个入口都放行。最后一条是授权模块的路由清单，这条流列在 `STREAM` 下，照着清单授权就对。这一步的调用都打在 A 上：策略是在 A 上写的，A 当场生效，其余副本最晚一分钟后跟上，见第八组。

### 十、限流：副本共用一份额度

`middleware/api_key_quota.go` 和 `interceptor/api_key_quota.go` 各挂了一个限流器：带 API key 的请求，每个 key 最多连发 4 个，之后每 15 秒补回一个；不带 key 的请求不受限，所以前面的场景都碰不到它。两个限流器都写了 `WithRedis`，桶放在 Redis 里，三个副本花的是同一个桶；不写的话每个副本各有一个桶，一个 key 合起来能连发 12 个。前三个副本记为 A、B、C：

```bash
A=$(pods | sed -n 1p); B=$(pods | sed -n 2p); C=$(pods | sed -n 3p); login "$A"
# quota POD KEY：在 POD 上带 API key 调一次它自己的 HTTP 接口，打印状态码、桶里还剩几个、被拒时几秒后再来。
quota() { kubectl -n $NS exec "$1" -c cluster -- curl -s -o /dev/null -A "$UA" -b "session_id=$SESSION" -H "X-API-Key: $2" -w '%{http_code} remaining=%header{x-ratelimit-remaining} retry-after=%header{retry-after}\n' 'localhost:8080/api/flags?_size=1'; }
```

#### 10.1 三个副本花的是同一个桶

```bash
for p in $A $B $C $A $B $C; do echo "$p $(quota $p alice)"; done
quota $A bob
kubectl -n $NS exec redis-0 -- redis-cli --scan --pattern 'gst:ratelimit:*'
kubectl -n $NS exec redis-0 -- redis-cli hgetall gst:ratelimit:api_key_http:alice
kubectl -n $NS exec redis-0 -- redis-cli pttl gst:ratelimit:api_key_http:alice
```

六个请求轮着落在三个副本上，`remaining` 依次是 3、2、1、0，第五、第六个被拒：`429`，`retry-after=15`，15 秒后桶里才有下一个令牌。每个副本各算的话，这六个都会放行。换一个 key（bob）用的是它自己的桶，还剩 3 个。Redis 里每个桶一个键 `gst:ratelimit:<限流器的名字>:<key>`（`gst` 是 `redis.namespace` 的默认值），存着剩余的令牌（`tokens`）和算出它的时刻（`at`，Redis 自己的时钟，微秒），过期时间就是桶重新装满还要多久，这里不到一分钟。

#### 10.2 gRPC 的限流器用它自己的桶

```bash
for p in $A $B $C $A $B; do rpc "$p" -v -H 'x-api-key: alice' -d '{"size":1}' localhost:8081 cluster.FlagService/ListFlag 2>&1 | grep -E 'x-served-by|grpc-retry-pushback-ms|Code:|Message:' | tr -s ' \n' ' '; echo; done
```

alice 在 HTTP 上的桶已经空了，在 gRPC 上照样先放行 4 个：两个限流器的名字不同（`api_key_http`、`api_key_grpc`），各用各的桶，名字在一个进程里也不许重复。第五个调用被拒，不管落在哪个副本上：`Code: ResourceExhausted`、`Message: too many requests`，尾部元数据 `grpc-retry-pushback-ms` 是离下一个令牌还有多少毫秒。

#### 10.3 Redis 没了：各副本各算各的，回来后自己接上

```bash
kubectl -n $NS scale statefulset/redis --replicas=0; kubectl -n $NS wait --for=delete pod/redis-0 --timeout=60s
for p in $A $B $C $A $B $C; do echo "$p $(quota $p carol)"; done
kubectl -n $NS scale statefulset/redis --replicas=1; kubectl -n $NS rollout status statefulset/redis --timeout=120s
sleep 10; login "$A"
for p in $A $B $C $A $B $C; do echo "$p $(quota $p carol)"; done
for p in $A $B $C; do kubectl -n $NS logs "$p" -c cluster | jq -R -c 'fromjson? | select(.msg | tostring | test("rate limiters")) | {ts, level, msg}'; done
for p in $A $B $C; do kubectl -n $NS exec "$p" -c cluster -- curl -s localhost:8080/metrics | grep '^gst_ratelimit_fallback_total{transport="http"}'; done
```

Redis 停掉期间看 `remaining`：3、3、3、2、2、2，每个副本用的是自己进程里的桶，限流还在，只是各副本之间不共用。每个副本上的第一个请求在限流器这里多等 250 毫秒，那是它等 Redis 答复的上限，之后的请求不再去问 Redis。这六个请求的状态码是 `500`（`failed to load session`），与限流无关：会话也存在 Redis 里，限流器放行之后，会话检查读不到会话。Redis 回来后各副本几秒内自己切回（限流器每 200 毫秒探一次，headless 名字重新解析得到也要几秒）：`remaining` 又是 3、2、1、0，后两个 `429`，三个副本重新共用一个桶。桶是新的，会话也要重新登录，因为 Redis 的数据随 Pod 一起没了。每个副本的日志里各有一条 WARN `rate limiters lost redis, every replica limiting on its own` 和一条 INFO `rate limiters reached redis again, the replicas sharing their buckets`；指标 `gst_ratelimit_fallback_total` 是这个副本在这段时间里用自己的桶判定的请求数，这里每个副本都是 2。

## 正式环境

- 这里三个副本都开着 `DATABASE_AUTO_MIGRATE=true`，是为了演示同时建表。正式环境的做法是：先用 `gg migrate` 建表，副本一律设成 `DATABASE_AUTO_MIGRATE=false`，让表结构变更走评审，而不是作为启动的副作用。
- 建表和播种用的启动锁绑定数据库会话，副本要直连主库，或者走会话级连接池；经过按事务复用连接的代理，这把锁会失效。
- 多节点集群打开清单里注释掉的 `topologySpreadConstraints`，数据库换成真正的持久存储；口令这类 Secret 的生成和轮换由部署流程负责，root 的口令也在内：它只在第一次启动时写进库，之后改口令走 iam 的接口，换 Secret 不会改掉已经播种的账号。

```bash
examples/cluster/scripts/down.sh
```
