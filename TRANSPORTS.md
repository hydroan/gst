# gst 双传输架构

gst · HTTP 与 gRPC 两条传输线

一份模型声明，两条传输线：HTTP 经 gin 与 router，gRPC 经生成的 pb 适配层与拦截器链，在 controller 汇合成同一套流程，最后到达只写一份的 service 代码。下面按「声明 → 生成 → 注册 → 监听与链 → 分发与适配 → 共用流程 → service」七层摊开，左栏只属于 HTTP，右栏只属于 gRPC，中栏两边共用。

这页只画全景：每一层是什么、谁负责、怎么接到下一层。参数、文案、边界情况这些细节不进来，以代码和各包的注释为准。

## 1. 总览：三栏七层

<div style="max-width: 1200px; box-sizing: border-box; position: relative; background: #fafbfc; padding: 20px; border-radius: 6px; border: 1px solid #e5e7eb;">
  <style scoped>
    .arch-main { flex: 1; min-width: 0; }.arch-title { text-align: center; font-size: 22px; font-weight: bold; color: #1f2937; margin-bottom: 16px; }
    .arch-layer { margin: 8px 0; padding: 14px; border-radius: 6px; box-shadow: 0 1px 3px rgba(0, 0, 0, 0.04); }.arch-layer-title { font-size: 13px; font-weight: bold; margin-bottom: 10px; text-align: center; }
    .arch-grid { display: grid; gap: 8px; }.arch-grid-3 { grid-template-columns: repeat(3, 1fr); }
    .arch-box { border-radius: 4px; padding: 8px; text-align: center; font-size: 12px; font-weight: 600; line-height: 1.45; color: #1f2937; background: #ffffff; border: 1px solid #e5e7eb; }
    .arch-layer.stage { background: #ffffff; border: 1px solid #e5e7eb; }.arch-layer.stage .arch-layer-title { color: #374151; text-align: left; }
    .lane-head { display: grid; grid-template-columns: repeat(3, 1fr); gap: 8px; margin-bottom: 4px; }.lane-head div { font-size: 11px; font-weight: bold; letter-spacing: 0.05em; text-align: center; padding: 4px; border-bottom: 2px solid; }.lane-head .http { color: #0b7285; border-color: #0b7285; }.lane-head .shared { color: #9a6408; border-color: #9a6408; }.lane-head .grpc { color: #6741c9; border-color: #6741c9; }
    .arch-box.lane { text-align: left; font-weight: 400; background: #fcfcfd; }.arch-box.lane b { display: block; font-weight: 700; margin-bottom: 4px; }.arch-box.lane ul { margin: 0; padding-left: 14px; }.arch-box.lane li { margin: 2px 0; }.arch-box.lane code { font-size: 12px; color: #1f2937; background: #e6ebf1; padding: 0 4px; border-radius: 3px; }
    .arch-box.http { border-top: 3px solid #0b7285; }.arch-box.http b { color: #0b7285; }.arch-box.shared { border-top: 3px solid #9a6408; }.arch-box.shared b { color: #9a6408; }.arch-box.grpc { border-top: 3px solid #6741c9; }.arch-box.grpc b { color: #6741c9; }
    .arch-arrow { text-align: center; color: #9ca3af; font-size: 14px; line-height: 1; margin: -2px 0; }
  </style>
  <div class="arch-title">gst 双传输架构：HTTP 线 · 共用 · gRPC 线</div>
  <div class="arch-main">
    <div class="lane-head"><div class="http">HTTP 线</div><div class="shared">两边共用</div><div class="grpc">gRPC 线</div></div>
    <div class="arch-layer stage">
      <div class="arch-layer-title">① 声明 · 开发者写 model</div>
      <div class="arch-box lane shared"><b>model/**/*.go：结构体 + Design()</b><ul><li>字段带 <code>json</code>、<code>gorm</code>、<code>pb</code> 三种 tag；<code>pb</code> 是 gRPC 字段号，1–10 留给框架（Base 的五个字段是 1–5，tenant.Scope 的 tenant_id 是 6），业务字段从 11 起，缺号由 gg gen 补上。</li><li><code>Design()</code> 顶层：<code>Migrate()</code>、<code>GRPC()</code>、<code>Endpoint()</code>、<code>Param()</code>、<code>Route()</code>；动作块 Create / Get / List / Update / Patch / Delete 及四个 Many、Import / Export / SSE、Stream。</li><li>块内关键字：<code>Public()</code>、<code>Exact()</code>、<code>Flatten()</code>、<code>Service()</code> 或 <code>Service("name")</code>、<code>Payload[T]()</code>、<code>Result[T]()</code>、<code>StreamingPayload[T]()</code>、<code>StreamingResult[T]()</code>。</li><li><code>internal/dsl</code> 在 gg 阶段解析并校验：非函数字面量的块、非关键字语句、流式动作没用 Service 起名，都在生成前报错；两个动作撞同一个 service 文件、类型或包，由 <code>internal/modelsource</code> 跨模型文件查出，同样在生成前报错。</li></ul></div>
    </div>
    <div class="arch-arrow">▼</div>
    <div class="arch-layer stage">
      <div class="arch-layer-title">② 生成 · gg gen</div>
      <div class="arch-grid arch-grid-3"><div class="arch-box lane http"><b>router/router.gen.go</b><ul><li>每个动作一条 <code>router.Register[M,REQ,RSP](group, route, cfg, phase)</code>，路由串带 <code>/api</code> 前缀。</li><li><code>model/apidoc.gen.go</code>：Swagger 注释，服务启动后在 <code>/docs/index.html</code>。</li></ul></div><div class="arch-box lane shared"><b>main.go、model.gen.go、service.gen.go、骨架</b><ul><li><code>main.go</code> 空导入 configx / cronjob / middleware / interceptor / pb 并调 bootstrap。</li><li><code>model/model.gen.go</code>：模型注册与 <code>XxxCols</code> 列引用。</li><li><code>service/service.gen.go</code>：<code>service.Register[*svc](phase, "/api/…")</code>，键是 route|phase。</li><li>新 service 文件旁生成 <code>_test.go</code> 骨架（含 main_test.go），里面的示例请求都走 httpclient 包，Stream 也是。</li></ul></div><div class="arch-box lane grpc"><b>pb/ 镜像 model 目录</b><ul><li><code>x.proto</code>：从 Go 类型与 Design() 推导，包名 <code>&lt;app&gt;[.&lt;dir&gt;]</code>（app 是模块路径去掉主版本后缀的末段），注册路径是 app 名加 pb/ 下的路径（<code>tmpapp/board/feed.proto</code>，Buf 的「目录即包名」规则），两个服务链接进同一二进制也不撞，外部使用时把 pb/ 复制成名为 app 的目录放进 proto 根目录即可；对照已提交文件拒绝改号、改类型、删 service / rpc / 消息、改流向，请求响应消息按字段名沿用已提交号，自动写 <code>reserved</code>。</li><li>进程内 protocompile 编译，经 <code>gghelper.PinnedCommand</code> 驱动 protoc-gen-go / protoc-gen-go-grpc 得到 <code>x.pb.go</code>、<code>x_grpc.pb.go</code>。</li><li>gg 自己写 <code>x.gen.go</code>（适配层）与每个 pb 包一个的 <code>pb.gen.go</code>（注册；根目录的空导入子包，main.go 只导入根目录）。</li><li>gg check 查 pb tag，gg gen 写盘前对 pb/ 的 Go 文件做类型检查、删过期的 Go 文件，gg prune 清过期的 .proto。</li></ul></div></div>
    </div>
    <div class="arch-arrow">▼</div>
    <div class="arch-layer stage">
      <div class="arch-layer-title">③ 注册 · 进程 init，两边写进同一张服务表</div>
      <div class="arch-grid arch-grid-3"><div class="arch-box lane http"><b>router.Register → gin 路由</b><ul><li>每个 phase 一个 <code>controller.XxxHandler</code>（CreateHandler … DeleteManyHandler、Import / Export / SSE / Stream）。</li><li>Public 路由挂公开组，其余挂认证组；两个组都直接挂在根上，路由串自带 <code>/api</code>。</li></ul></div><div class="arch-box lane shared"><b>注册表与模块</b><ul><li>服务注册表（<code>internal/service</code>）按 route|phase 存 service，重复注册 panic。</li><li>模型注册表；模块的 <code>Register()</code> 只注册模型与路由。</li><li>项目在 <code>middleware/middleware.go</code>、<code>interceptor/interceptor.go</code> 里显式挂认证检查。</li></ul></div><div class="arch-box lane grpc"><b>pb.gen.go → grpc.Register</b><ul><li><code>grpc.Register[S](RegisterXServiceServer, xService{}, grpc.Method{Name, HTTPMethod, Route, Public}…)</code>。</li><li><code>grpcserver</code> 记下每个 rpc 对应的 HTTP 动作与 <code>/api/…</code> 路由，供鉴权与日志用。</li></ul></div></div>
    </div>
    <div class="arch-arrow">▼</div>
    <div class="arch-layer stage">
      <div class="arch-layer-title">④ 监听与链 · bootstrap 起两个监听</div>
      <div class="arch-grid arch-grid-3"><div class="arch-box lane http"><b>gin，[server] 默认 8080</b><ul><li>内建链 <code>middleware.Builtin()</code>：abortInterrupted → requestTrace → accessLogger → bodyLogger → recovery → cors → routeParams → strictQuery → deadline（<code>server.write_timeout</code> 大于 0 时才挂，流式路由放行）。</li><li>两个路由组上先挂框架自己的：认证组的认证标记，所有 API 路由的并发上限（<code>server.max_in_flight_requests</code>，流式路由不占名额）；再挂 <code>middleware.Register</code> 的通用中间件；认证组再挂 <code>middleware.RegisterAuth</code> 的。</li></ul></div><div class="arch-box lane shared"><b>bootstrap</b><ul><li><code>router.Init()</code> 装好路由后 <code>RegisterGo(router.Run, grpcserver.Run)</code> 并行起监听。</li><li>logger、metrics、tracing、database、redis 两边共用同一份初始化。</li></ul></div><div class="arch-box lane grpc"><b>grpc.NewServer，[grpc] 默认 8081</b><ul><li>一元链与流链同序：调用范围（unaryScope、streamScope，追踪号、计时进指标、访问日志都在这一环）→ recovery → <code>interceptor.Register</code> 的通用拦截器（health、reflection 不经过）→ <code>interceptor.RegisterAuth</code> 的鉴权拦截器（Public 方法与 health、reflection 不经过）；一元链在 recovery 之后多两环，流链没有：deadline（<code>server.write_timeout</code> 大于 0 时才挂）与并发上限（<code>server.max_in_flight_requests</code>，health 不经过）；流链最内层再加 streamShutdown，停机时让流答 Unavailable 结束。</li><li>OTEL 开着时加 otelgrpc stats handler；health 服务（整体与每个服务）、反射（可关）、keepalive 与 ping 策略、连接寿命、消息上限、TLS。</li><li>没有注册任何服务就不开监听。</li></ul></div></div>
    </div>
    <div class="arch-arrow">▼</div>
    <div class="arch-layer stage">
      <div class="arch-layer-title">⑤ 分发与适配 · 把请求变成流程的参数</div>
      <div class="arch-grid arch-grid-3"><div class="arch-box lane http"><b>controller.XxxHandler（gin.HandlerFunc）</b><ul><li>从 gin 取路径参数、query（urlquery 解析 <code>field[op]</code>、<code>_sort_by</code>、<code>_page</code>）、JSON body。</li><li>自定义 Payload / Result 的动作走 <code>serviceHandler</code>：Get / List 不绑 body，Create 遇 multipart 不绑。</li></ul></div><div class="arch-box lane shared"><b>action 与 call</b><ul><li><code>action</code>：某模型在某条路由上的一个动作，两种传输共用；查服务表、建 span。</li><li><code>call</code>：WithParams、控制器 span，错误统一经 refuse / invalid / fail / failService 映射，各传输给自己的文案。</li></ul></div><div class="arch-box lane grpc"><b>pb/x.gen.go 的 handler</b><ul><li><code>XFromProto(req)</code>（窄整数越界、json.Number 不是数字字面时答 InvalidArgument）→ <code>grpc.CreateCall[M](route)(ctx, params, m)</code> 等十个工厂，自定义动作 <code>ServiceCall[M,REQ,RSP](phase, route)</code>，都薄转发到 <code>internal/controller</code>。</li><li>FieldMask → paths；<code>grpc.Query / Filters</code> 渲染成 url.Values，走 HTTP 同一套解析；结果 <code>XToProto</code>。</li><li>流：<code>ServerStreamCall / ClientStreamCall / BidiStreamCall</code>。</li></ul></div></div>
    </div>
    <div class="arch-arrow">▼</div>
    <div class="arch-layer stage">
      <div class="arch-layer-title">⑥ 共用流程 · internal/controller</div>
      <div class="arch-box lane shared"><b>十个标准动作的流程（create.go … delete_many.go、flow.go）</b><ul><li>模型钩子（CreateBefore …）与 service 钩子（Filter、ListAfter …）按同一顺序跑，事务与审计在这一层。</li><li><code>gst.ServiceContext</code> 与传输无关，元数据来自 <code>requestctx.Metadata</code>：ClientIP、UserAgent、Host、TLS、Route、Path、Method、RequiresAuth；gRPC 侧 Route、Method 取注册时描述的该动作的路由与 HTTP 方法（流式为 STREAM），Path、RequestURI 是 FullMethod，非 List/Get 动作的 Query 为空。</li><li>校验单点：binding tag 整体校验，自定义动作的空 body 按零值请求校验、和 gRPC 未设置的 payload 一致；Patch / PatchMany 只校验被点名的字段（HTTP 按 body 键，gRPC 按 update_mask），点名的字段整体替换，不论它是标量、时间还是结构体，掩码只认顶层键、不点进字段内部；id、created_at 这类框架管理的字段两线都不改、点了也跳过，tenant_id 在建行时按调用者的租户盖上、之后不再写，普通调用者传的值两线都不认（gRPC 生成的 FromProto 根本不读它），跨租户身份经 HTTP 创建时能在请求体里点名租户（见第 9 节），模型没有的字段 HTTP 忽略 body 里的键、gRPC 拒绝掩码里的路径，一个可改字段都没点到时 HTTP 整行按原样写回、gRPC 拒绝；批量逐条校验，UpdateMany / PatchMany 同一个 id 出现两次两线都拒绝。gin 的校验器在框架包初始化时配成按 json 名称呼字段、失败句子用英文翻译，项目自己用 gin 的 ShouldBind 时错误里的字段名也是 JSON 名。</li><li>数据库经 <code>database.Database[T](ctx)</code>，列名只来自 gorm schema。</li></ul></div>
    </div>
    <div class="arch-arrow">▼</div>
    <div class="arch-layer stage">
      <div class="arch-layer-title">⑦ service · 业务代码只写一份</div>
      <div class="arch-box lane shared"><b>service.Base[M, REQ, RSP] 与 Service("name") 的结构体</b><ul><li>标准动作：嵌 <code>service.Base</code>，按需覆盖钩子；自定义动作：<code>Create(ctx, req) (rsp, error)</code> 这类方法。</li><li>流式动作：<code>Stream(ctx, req, stream)</code> 三种签名之一，两条线都调用它：gRPC 的流式 rpc 和 HTTP 的 WebSocket 连接。</li><li>HTTP 独有的动作：SSE 的 <code>SSE(ctx) error</code>、Import 的 <code>Import(ctx, reader)</code>、Export 的 <code>Export(ctx, models…)</code> 只在 HTTP 上被调用。模型声明了 GRPC() 时，这三种动作以外的 service 用了 <code>FormFile</code>、<code>Data</code> 这类 HTTP 专属方法，gg check 会拦，因为 gRPC 上没有这些东西；没声明 GRPC() 的模型不受此限。<code>sse.Serve</code> 只属于 SSE 动作：别的动作的 service 调用它，不论模型声没声明 GRPC()，gg check 都会拦，运行时它也直接返回错误。</li><li>service 代码不 import gin 与 grpc；还能感知到传输的只剩 ServiceContext 元数据的取值（gRPC 上 Path 与 RequestURI 是 FullMethod，非 List/Get 动作的 Query 为空）。</li></ul></div>
    </div>
  </div>
</div>

## 2. 请求时序

同一个 Create 动作在两条线上各走一遍。差别只在前半段：谁解析请求、谁做认证；从流程开始往后完全相同。

### HTTP：POST /api/records

```plantuml
@startuml
autonumber
skinparam participant {
  BackgroundColor #dae8fc
  BorderColor #6c8ebf
}
skinparam sequence {
  ArrowColor #333333
  LifeLineBorderColor #999999
}

participant "客户端" as client
participant "gin 内建链" as builtin
participant "认证中间件" as auth
participant "CreateHandler" as handler
participant "create 流程" as flow
participant "service" as svc

client -> builtin : POST /api/records
builtin -> builtin : tracing、访问日志、body 日志、recovery、cors、路径参数、严格 query
builtin -> auth : 非 Public 路由进认证组
auth -> auth : RegisterAuth 挂的中间件按注册顺序跑
auth -> handler : 绑定 body、query、路径参数
handler -> flow : binding 校验后调流程
flow -> svc : 模型钩子、service 钩子、数据库
svc --> flow : 结果
flow --> handler : 结果或 gst.Error
handler --> client : 成功一律 200，失败按 4xx 或 5xx
@enduml
```

### gRPC：RecordService.CreateRecord

```plantuml
@startuml
autonumber
skinparam participant {
  BackgroundColor #dae8fc
  BorderColor #6c8ebf
}
skinparam sequence {
  ArrowColor #333333
  LifeLineBorderColor #999999
}

participant "客户端" as client
participant "内建拦截器" as builtin
participant "项目拦截器" as project
participant "record.gen.go handler" as handler
participant "create 流程" as flow
participant "service" as svc

client -> builtin : CreateRecord，metadata 带 authorization
builtin -> builtin : 调用范围取 trace id 与元数据，指标，recovery，deadline
builtin -> project : Register 的通用拦截器
project -> project : RegisterAuth 的鉴权拦截器按注册顺序跑；Public 方法跳过
project -> handler : 进入生成的 handler
handler -> handler : RecordFromProto，FieldMask 变 paths，Query 变 url.Values
handler -> flow : grpc.CreateCall(route)(ctx, params, m)
flow -> svc : 同一套模型钩子、service 钩子、数据库
svc --> flow : 结果
flow --> handler : 结果或 gst.Error
handler --> client : RecordToProto；失败映射成 status
@enduml
```

## 3. 生成产物对照

一个声明了 `GRPC()` 的 `model/record.go`，gg gen 会写出或改写这些文件。没有 GRPC() 的项目只有 HTTP 与共用两列，pb/ 与 interceptor/ 不存在。

| 层 | HTTP 线 | 两边共用 | gRPC 线 |
|---|---|---|---|
| 入口 | | `main.go`（导入与注册），`main_test.go` | main.go 多两行空导入：`pb`、`interceptor` |
| 模型 | `model/apidoc.gen.go` | `model/model.gen.go` | 模型文件里缺的 `pb` tag 由 gen 补号并回写 |
| 接口定义 | Swagger 注释，运行期出 `/openapi.json` | | `pb/record.proto`：`RecordService`，每个 rpc 独享 `XxxRequest / XxxResponse`，List 请求带 filters 与 size，没嵌 Cursor 的带 page、嵌了的带游标，嵌 Query 的带 expand 与排序（游标列表不带排序），Patch 带 `google.protobuf.FieldMask` |
| 传输代码 | `router/router.gen.go` | `service/service.gen.go` | `pb/record.pb.go`、`pb/record_grpc.pb.go`（插件写），`pb/record.gen.go`（适配层：服务类型 `recordService`、`RecordToProto / RecordFromProto`），每个 pb 包一个 `pb.gen.go`（注册，根目录的空导入子包） |
| 业务骨架 | | `service/record/<name>.go` 与同名 `_test.go`（生成一次，之后归项目；骨架里的示例请求都走 `httpclient` 包） | |
| 模块代码 | `middleware/` 下模块的中间件（gg module copy） | module 的 model 与 service 子树 | `interceptor/` 下模块的拦截器（只在项目有 GRPC() 模型时复制） |
| 清理 | | `gg gen` 删过期的 .gen.go、.pb.go，`gg prune` 删过期的 .proto | 过期的 Go 文件 gg gen 写盘时顺手删掉；.proto 带着 reserved，留给 prune，删前提醒先搬走保留号；prune 也认孤儿拦截器文件 |

## 4. 身份、鉴权与错误

两条线的认证与授权都挂在 `RegisterAuth` 上；框架在这里管的是挂在哪、凭证从哪取、拒绝怎么答、调用者记在哪、失败答什么形状。

| 环节 | HTTP | gRPC | 共用的实现 |
|---|---|---|---|
| 挂载 | `middleware.RegisterAuth` 收的中间件只作用于非 Public 路由 | `interceptor.RegisterAuth` 收的拦截器经 selector 放过 Public 方法与 health、reflection；拦截器返回的 status 错误原样答复，gst 错误按其 HTTP 状态映射、只带 msg，其他错误答 Internal | 项目在自己的 middleware/ 与 interceptor/ 注册文件里显式挂，链按注册顺序跑 |
| 凭证 | 请求头与 Cookie | metadata，`grpc.Bearer(ctx)` 取 `authorization: Bearer …` 的值 | |
| 调用者 | gin 上下文里的用户 | `grpc.WithCaller / CallerOf`，写进访问日志 | `requestctx.Metadata` 里的调用者；trace id 在 `execctx` |
| 失败的形状 | JSON 错误体 `{msg, data, trace_id}`，状态码取 `gst.Error` 的 status，没有业务状态码；`data` 恒为 null，请求因字段被拒时多一个 `error` 成员 `{field_violations: [{field, description}]}`；没有 `gst.Error` 的错误是服务端自身的故障，答 500「The server could not process the request.」 | `gst.Error` 映射成 status code 加同一句 msg；框架自己的拒绝（Internal、Unimplemented、Canceled）同样只有 status | `gst.NewError / NewErrorWithCause` |

HTTP 状态到 gRPC status 的映射（`grpcstatus.Error`）：

- 400 → InvalidArgument；401 → Unauthenticated；403 → PermissionDenied；404 → NotFound；408、504 → DeadlineExceeded；499 → Canceled。
- 409 → Aborted（和已有的数据或正在进行的事冲突，稍后重来；乐观锁冲突也是它），其中唯一键重复（错误链里带 `database.ErrDuplicatedKey`）→ AlreadyExists，外键不满足（带 `database.ErrForeignKeyViolated`，指向不存在或还被引用的记录）→ FailedPrecondition；service 自己先查到重复再答 409 的，把 `database.ErrDuplicatedKey` 作为原因带上（`gst.NewErrorWithCause(http.StatusConflict, msg, database.ErrDuplicatedKey)`）才答 AlreadyExists；412 → FailedPrecondition；429 → ResourceExhausted；501 → Unimplemented；503 → Unavailable。
- 单条新建、更新、局部更新撞上唯一键（主键也算）时，两条线的 409 / AlreadyExists 都点名键里客户端发来的字段，明细的形状与校验失败相同（HTTP 的 `error.field_violations`，gRPC 的 `google.rpc.BadRequest`）：一个字段时说明是 `code has already been taken`，几个字段合起来唯一时每个字段都列、说明同是 `the combination of kind, label has already been taken`。记录归属的租户列是键的范围，`json:"-"` 的列客户端看不到，都不点名。批量动作是一条语句整批写，认不出是哪一项，不点名；数据库没说出撞的是哪个键时（不带 cgo 构建的 SQLite）同样只答那句 msg。
- 其他 5xx → Internal；其他 4xx → InvalidArgument；数据库未知错误与钩子里的非 gst.Error → Internal，和 HTTP 的 500 同一句文案；请求消息校验失败 → InvalidArgument，message 是点名字段的句子（`name is a required field`，多个字段用分号连，字段用 JSON 名路径，批量项带 `items[1].`），并附 `google.rpc.BadRequest` 明细逐字段列出；HTTP 的 `msg` 是同一句，同一份明细列在信封的 `error.field_violations` 里，每项的 `field`、`description` 与 BadRequest 的逐字相同；panic 经 recovery → Internal；生成的 ToProto 写不出的值（只定义 `MarshalText` 的类型碰到它的方法写不出的值）→ Internal，访问日志记下原因，和 HTTP 编码响应失败答 500 同一口径。
- 请求消息里 HTTP 收不进来的值由生成的 FromProto 当场拒绝，答 InvalidArgument「invalid value for field 'rank'」并附 `google.rpc.BadRequest` 明细：窄整数越界（`grpc.Narrow`）、不是 JSON 数字的字符串，以及可选字段显式给的空串和切片、数组元素与 map 值里的空串（`grpc.NumberFromProto`，元素与值没有「未设置」，空串就不是数字）、Timestamp 超出公元 1 到 9999 年（`grpc.TimeFromProto`）、日期缺了年月日或不是日历上的日子（`grpc.DateFromProto`）、时段的时、分、秒不是钟面上有的（24 点、60 秒、负数，`grpc.TimeOfDayFromProto`）、不是合法 JSON 的文档字节（`grpc.Document`）、NaN 与无穷（`grpc.Finite`，可选指针、切片元素与 map 的值同样逐个经过），map 的窄整数键同样经 Narrow；只定义 `MarshalText` 的类型（`netip.Addr`、带该方法的枚举）在消息里是 string，经 `grpc.TextFromProto` 由类型自己的 UnmarshalText 读，读不出的文本同样拒绝，字段里的空串是「未设置」、读成零值，可选字段显式给的空串和切片元素、map 值照给的读；拒绝点名完整路径，和校验失败、HTTP 解码失败的写法一致：嵌套消息里的字段 `meta.score`（生成的转换经 `grpc.PathError`），切片元素 `points[1].x`、`stamps[0]`（`grpc.Element`），map 的值 `costs.k1`、键全是数字时 `by_rank[7]`（`grpc.Entry`），批量请求的项 `items[1].rank`（生成的批量 handler 经 `grpc.ItemError`），明细里的字段同样带完整路径。HTTP 上放不进字段的值由 JSON 解码当场拒绝，点名同一个字段、`msg` 相同，明细列在 `error.field_violations` 里；明细的说明文字两线各用各的原话，是有意的差异：HTTP 写这个 JSON 值放不进字段（`number 300 does not fit the field`），gRPC 写 FromProto 的原话（`300 is out of range`）。反方向生成的 ToProto 把字符串里的非法 UTF-8 逐字节换成 U+FFFD（`grpc.UTF8`，可选指针、切片元素与 map 的键值同样逐个经过），和 encoding/json 写出的一样，不让一条记录拖垮整页响应；空的 json.Number 元素与 map 值写成 `0`（`grpc.NumberToProto`），也和 encoding/json 写出的一样，读回不被拒；只定义 `MarshalText` 的类型经 `grpc.TextToProto` 写出它的文本（可选指针、切片元素与 map 值同样逐个经过），类型写不出的值是服务端自身的故障，答 Internal。
- 客户端已取消的请求按取消作答，不算服务端故障：HTTP 答 499、gRPC 答 Canceled，msg 是 `context canceled`；HTTP 上标准动作的流程、自定义动作、Import / Export 把这次失败记成 Info、不记进 span，gRPC 上的自定义动作与流不记日志。一个请求超过 `server.write_timeout`（两条线同一个值，默认 15 秒，设成 0 不限时）是服务端没在时限内答复：HTTP 答 504、gRPC 答 DeadlineExceeded，msg 是 `request timeout`，由 HTTP 内建链末尾与 gRPC 一元链里的 deadline 作答，处理函数到点之后才给出的答复一律丢弃；到点时请求的 ctx 结束，两线的各个动作都照常记 Error 并记进 span。gRPC 上客户端自己带了更短期限的，以更短的为准。SSE、WebSocket 与 gRPC 的流不设这个时限。这一条由两条线各自的用例钉住（internal/middleware 的 TestBuiltinHoldsARequestToTheWriteTimeoutOfTheServer、internal/interceptor 的 TestAUnaryCallOutOfTimeIsAnsweredDeadlineExceeded），答的是同一个常量 `gst.TimeoutMsg`：时限在监听建好时就定了，对照表的各行共用一对监听，放不进一行只属于它的短时限。SSE 的流在打开之前就结束时不记日志，按结束的原因作答：客户端走了答 499，进程停机答 503，msg 是 `the server is shutting down`，和 gRPC 上停机结束的流答 Unavailable 用同一句。
- 同时在处理的请求数到了 `server.max_in_flight_requests`（两条线合在一起算，默认 1000，设成 0 不设上限）时，再来的请求当场被拒：HTTP 答 503、gRPC 答 Unavailable，msg 是 `the server is overloaded`（同一个常量 `inflight.OverloadedMsg`），次数记进 `gst_requests_rejected_total`。名额由 `internal/transport/inflight` 一处发放，HTTP 挂在两个路由组上、gRPC 挂在一元链里，都排在项目挂的中间件与拦截器之前。不占名额的两边对齐：SSE、WebSocket 与 gRPC 的流；HTTP 的探针、`/metrics`、接口文档与 gRPC 的 health、反射。两条线都告诉客户端一秒后再来：HTTP 的 503 带 `Retry-After: 1`，gRPC 的答复带尾部元数据 `grpc-retry-pushback-ms: 1000`（配置了重试策略的客户端按它等待）。这一条由两条线各自的用例钉住（internal/middleware 的 TestInFlightLimitHoldsTheAPIRoutesToTheSlots、internal/router 的 TestTheAPIRoutesShareTheSlotsAndTheListenersOwnTakeNone、internal/interceptor 的 TestAUnaryCallPastTheLimitIsAnsweredUnavailable），两条线取同一个计数由 internal/transport/inflight 的 TestTryAcquireRefusesTheRequestsPastTheLimit 钉住。
- 项目挂的按调用方限流（HTTP 的 `middleware/ratelimiter`、gRPC 的 `interceptor/ratelimiter`，同名的 `RateLimiter(Bucket{...})`）：每个键一个令牌桶，默认键是客户端地址（IPv4 按地址，IPv6 按 /64 网段），超了当场被拒，HTTP 答 429、gRPC 答 ResourceExhausted，msg 是 `too many requests`（同一个常量 `ratelimit.TooManyRequestsMsg`），次数记进 `gst_ratelimit_rejected_total`。桶的算法、建桶与默认键的归并由 `internal/transport/ratelimit` 一处实现，两条线各自一层适配；两边各挂各的限流器，桶不共用。桶默认放在进程里、各副本各算；两边同名的选项 `WithRedis(名字)` 把桶放进 Redis、各副本共用一份，Redis 没有答复或答的是错误时改用进程里的桶，这段时间判定的请求数记进 `gst_ratelimit_fallback_total`，名字在进程内两条线合在一起不许重复，所以 HTTP 与 gRPC 的限流器放进 Redis 后仍然各用各的桶。两条线都告诉客户端多久后再来：HTTP 带 `Retry-After`（离桶里下一个令牌的秒数，向上取整），gRPC 带尾部元数据 `grpc-retry-pushback-ms`（同一段时间的毫秒数）。gRPC 的流在建立时花一个令牌，和 HTTP 上一次请求相同。有意的差异：HTTP 的每个答复带 `X-RateLimit-Limit`、`X-RateLimit-Remaining`，gRPC 的答复不带额度。这一条由两条线各自的用例钉住（middleware/ratelimiter 的 TestRateLimiterAllowsBurstThenRefusesAndSaysWhenToComeBack、interceptor/ratelimiter 的 TestARefusalThroughTheServerTellsTheClientWhenToComeBack），共用的算法由 internal/transport/ratelimit 的用例钉住，放进 Redis 的桶与进程里的桶对同一串请求给出同样的判定由其中的 TestALimiterInRedisDecidesAsOneInTheProcessDoes 钉住。
- msg 与逐字段的 description 用进程配置的语言作答（`app.language`，英文、简体中文或繁体中文），两线是同一句，WebSocket 的关闭原因也是；`gst.Error` 里存的是原句，翻译发生在作答的那一刻（`i18n.Translate`），没登记译文的句子原样作答。字段校验的 description 例外：它在校验的那一刻就按进程的语言写好，错误和日志里也是这种语言；撞唯一键时点名字段的 description 同样在出错的那一刻写好。
- 路由参数为空或含 `/` 时两线都拒绝，HTTP 答 400、gRPC 答 InvalidArgument，msg 一字不差（`route parameter "parent" is required`、`route parameter "parent" must not contain "/"`）：gRPC 的参数来自请求消息开头的字段，两种值都送得进来；HTTP 上一个参数只对应路径的一段，含 `/` 的值送不进来，空值能，路径里的空段就是，`/records//items`。标准单条资源动作的 id 参数例外：gRPC 上它来自消息的 id 字段，留空时按字段名拒绝（`id is required`），HTTP 上它是路径的最后一段，送不进空值；挂在单条资源路由上的自定义动作没有自己的 id 字段，这个参数和其他参数一样拒绝。

## 5. 动作承载矩阵

规则一句话：动作在能承载它的每种传输上都提供；只有一种传输能承载的，只在那一种上提供。Import / Export / SSE 不进 .proto；Stream 在 HTTP 上是一条 WebSocket 连接，router.gen.go、接口文档、TS 类型和测试骨架里都照常有它；模型声明了 GRPC() 时它同时是流式 rpc，没声明就只走 WebSocket。

| 动作 | HTTP | gRPC（模型声明了 GRPC()） | 说明 |
|---|:---:|:---:|---|
| Create / Get / List / Update / Patch / Delete | ✓ | ✓ | rpc 名 = 动作名 + 模型名，嵌套路由加 `By<参数>`；不要求 Service() |
| CreateMany / UpdateMany / PatchMany / DeleteMany | ✓ | ✓ | 批量逐条校验，`items`（DeleteMany 是 `ids`）一项都没有即拒绝、不进钩子，UpdateMany / PatchMany 同一个 id 出现两次即拒绝；PatchMany 的每一项就是单条 Patch 的请求（id、记录、update_mask），和单条一样以项的 id 为准、记录自带的 id 不读，项里的路由参数与外层不一致即拒绝；带版本号的模型先查完每一项的版本号，再逐项校验字段，同一批几项各有缺陷时两线拒绝同一项 |
| Route() 里的自定义动作 | ✓ | ✓ | rpc 名 = Service 名 + 模型名；Payload 挂成 `payload`，Result 挂成 `result` |
| Import / Export / SSE | ✓ | — | 文件流与事件流只有 HTTP 能承载；gg check 在 GRPC() 模型的其他 service 里拦住 HTTP 专属的 ServiceContext 方法（Cookie、FormFile 等），这三种动作自己的 service 文件不扫；`sse.Serve` 由另一条规则管，任何模型都只许 SSE 动作的 service 调用。运行期在 gRPC 调用里碰到这些方法或 `sse.Serve`，调用一律答 Internal，钩子一返回就拦：Before 钩子里的在写库之前拦下，After 钩子里的在写库之后（和 After 钩子返回错误一样，行已写入） |
| Stream | ✓ | ✓ | 只允许自定义动作，必须 Service("name")；HTTP 上是 `GET` 握手打开的一条 WebSocket 连接，接口文档里写成成功答 101 的 `GET`，说明里写明两侧各发什么消息 |

## 6. 流式动作

流在两条线上各有一个入口，service 代码是同一份：HTTP 上是一条 WebSocket 连接，不需要 GRPC()；模型声明了 GRPC() 时它同时是流式 rpc。下面先讲 gRPC 这条支线，它的声明、生成、运行时各加一段，其余复用一元调用的 call 与错误映射；HTTP 上的入口在本节末尾。

声明与生成：

- `Stream(func(){ Service("watch"); Payload[*Req](); StreamingResult[*Rsp]() })`：Payload / Result 写一问一答的一侧，Streaming 版写流的一侧，至少一侧是流，三种组合都支持。
- .proto：`rpc WatchFeed (WatchFeedRequest) returns (stream WatchFeedResponse)`；请求消息开头仍是路由参数。
- `x.gen.go`：服务端流把 `srv.Send` 交给流程；路由带参数时，客户端流与双向流先用 `grpc.FirstMessage(srv.Recv)` 读首条消息取路由参数，再把它当第一条交回，不带参数的直接把 `srv.Recv` 交给流程；第二条起的消息里的路由参数留空或与首条相同放行，不同的那条让 Recv 返回 InvalidArgument（`message 3 names the feed parameter "b", the first names "a"`，`grpc.SameParams`），和批量项对外层参数的规则一样。
- 动作：流式 rpc 登记的方法是 `STREAM`，`grpc.Route(ctx)` 与 gRPC 访问日志的 method 都是它，路由是声明的 `/api/…` 路径，也就是它在 HTTP 上握手的路径。HTTP 上握手用的是 `GET`，但路由清单 `router.Routes()` 把这条路由列在 `STREAM` 下，`router.Route(c)` 对打到这条路由的请求答的也是 `STREAM`，按路由登记判、不看请求头：按动作词授权时两条线认同一个词。

运行时与 service 签名：

- 拦截器在首条消息前跑一次，访问日志一条流记一条，状态取流结束时的。
- 请求逐条 normalize 与校验，被拒的那条让 Recv 返回错误，调用答 InvalidArgument。
- 服务端流：`Stream(ctx *gst.ServiceContext, req REQ, stream *gst.ServerStream[RSP]) error`。
- 客户端流：`Stream(ctx, stream *gst.ClientStream[REQ]) (RSP, error)`，对方发完 Recv 答 io.EOF。
- 双向流：`Stream(ctx, stream *gst.BidiStream[REQ, RSP]) error`。
- ctx 取消即流结束：客户端停掉 watch 答 Canceled，不算错误，服务察觉 ctx 结束后返回 nil 也一样；进程停机时流的 ctx 同样结束，正等客户端下一条消息（或首条）的 Recv 也随之返回，调用答 Unavailable「the server is shutting down」，客户端据此换副本重连（一元调用照常排空）。

HTTP 入口（`controller.StreamHandler`，router 按 `GET` 为它注册路由并标成流式路由）：

- 握手是一次普通的 `GET` 请求，和别的路由一样走完整条中间件链之后才升级成连接；跨源页面的握手按 `server.websocket_origins` 放行，名单里写坏的模式启动时直接报错。
- 同一个 Stream 动作跑在一条 WebSocket 连接上：一帧文本是一条 JSON 消息，客户端发一帧 `null` 表示发完；服务端流的请求是客户端发的第一帧。请求逐条照 HTTP 请求体的口径解码、normalize 与校验。
- 连接打开之前照普通请求答信封：握手被拒按拒绝的状态答，没有对应 Stream 方法答 501。
- 连接打开之后，结果由连接的关闭码带回：正常结束 1000；`gst.Error` 是 4000 加它的 HTTP 状态，原因是 msg；其他错误 4500；停机 1001「the server is shutting down」。服务端流的请求在 `server.read_timeout` 内没到按 4408 关，请求之后再发消息按 1008 关；被拒的那条请求按 4400 关，原因是点名字段的句子。访问日志在 status（握手的 101）之外多记一个 `close_code`。
- 与 gRPC 入口由对照用例 TestTransportsCarryAStreamAlike 逐场景比对（收到的消息、结束状态按第 4 节的映射、msg 逐字）。两线有意不同的两处：service 从上下文读到的动词，HTTP 上是握手的 `GET`，gRPC 上是 `STREAM`，授权不读这个动词，两条线都按 `STREAM` 判（HTTP 上由 `router.Route` 给出），一条写着 `STREAM` 的策略同时放行两条线，写着 `GET` 的放行不了任何一条；没有对应 Stream 方法的动作，HTTP 在连接打开前答 501 的信封，gRPC 答流的状态 Unimplemented。另有两处只在 HTTP 上有，是传输本身带来的：服务端流的请求是连接上单独的一帧，所以才有「请求在 `server.read_timeout` 内没到按 4408 关」这一步，gRPC 的请求随调用一起到达，框架没有等它的环节；客户端可以不发请求就发 `null` 结束，这时按零值请求照常校验后调用 service，gRPC 的标准客户端发不出这样的调用。

```plantuml
@startuml
autonumber
skinparam participant {
  BackgroundColor #dae8fc
  BorderColor #6c8ebf
}
skinparam sequence {
  ArrowColor #333333
  LifeLineBorderColor #999999
  GroupBackgroundColor #f5f5f5
  GroupBorderColor #cccccc
}

participant "客户端" as client
participant "拦截器链" as chain
participant "feed.gen.go handler" as handler
participant "ServerStreamCall" as call
participant "service.Stream" as svc

client -> chain : WatchFeed 请求，流打开
chain -> handler : 首条消息前跑完整条链
handler -> call : 路由参数、请求消息、srv.Send
call -> svc : Stream(ctx, req, stream)
loop 直到 ctx 结束或 service 返回
  svc -> call : stream.Send(rsp)
  call --> client : 一条响应
end
svc --> call : nil 或错误
call --> client : OK，或映射后的 status；取消答 Canceled，停机答 Unavailable
@enduml
```

## 7. 生命周期与观测

启动到停机：

- bootstrap 顺序：配置 → 日志 → 数据库与 redis 等 → `router.Init()`（内建链、路由、模块）→ `RegisterGo(router.Run, grpcserver.Run)`。
- gRPC 监听只在有注册服务时启动；启动时若有非 Public 方法却没挂鉴权拦截器，打一条 Warn。
- 停机：`router.Drain()` 让 `/-/readyz` 答 503，`grpcserver.Drain()` 让 health 答 NOT_SERVING，等 shutdown_delay 过去，再跑 cleanup：`router.Stop` 与 `grpcserver.Stop` 并发、共用一个 30 秒窗口（HTTP 等在途请求、SSE 流即刻结束，WebSocket 连接的 ctx 即刻结束、各自以 1001 关闭，窗口用完还开着的直接切断；gRPC 的 GracefulStop 等一元调用、在途流的 ctx 即刻结束并答 Unavailable，窗口用完强制断开），之后组件在自己的 30 秒窗口里停。
- 多副本下客户端靠这两个探针切走流量；k8s 的 readinessProbe 打 HTTP，gRPC 的 native health probe 打 health 服务，可指名一个服务。

观测两边对齐：

- 访问日志：HTTP 写 access.log，gRPC 由调用范围写 grpc.log，每次请求一条；两条线共用的键里，internal/logfield 声明过的经它的构造函数写出，ip、user_agent、error 写的是字面量，每个键只有一种类型由 selfcheck 守住；HTTP 的 status 是数字状态码，gRPC 的状态码名记在 grpc_code（两套码不共用一个键），失败再加 error 字段。拦截器以非 status 错误拒绝时，原因连同 trace_id 记在框架日志（全局 logger），级别按下一条的规则定，不进 grpc.log。
- 失败日志：controller 对它作答的每一次失败记一条，级别两边同一条规则，按答复的 HTTP 状态定（`gst.FailureLevel`）。服务端自己的故障（5xx，或没带状态的错误）记 Error，并记进 controller 与 service 的 span。客户端原因的失败不记进这两个 span：403、408、412、429 记 Warn，其余 4xx 记 Info，三种 409（重复键、乐观锁冲突、外键不满足）也在其中。408 与 504 在 gRPC 上同映射到 DeadlineExceeded，级别照状态分开：408 是客户端没按时送到，记 Warn；504 是服务端没按时答完，记 Error。
- 客户端地址：两边对同名的转发头部都把多行（gRPC 是多个元数据值）用逗号合起来读，再按 server.trusted_proxies 从右往左认。
- 操作审计：开着 `audit.enabled` 时，每个动作结束记一条事件交给项目登记的出口，两条线记同一条。记录点在 controller 里只有一处（`recordOperation`）：十个流程包住流程体，自定义动作与流包住 service 的方法；结果取答复的 HTTP 状态与那句话，gRPC 的状态码由它映射而来、不进事件。动作开始之前被拒的请求两边都不记。流在结束时记一条，客户端结束或停机收尾算成功，service 的错误记它的状态；gRPC 上 service 调了只有 HTTP 才有的方法，记成它答的服务端故障。service 用 `audit.SetRecord`、`SetBefore`、`SetAfter`、`Annotate` 往事件里补信息，两边同一份实现。Import、Export、SSE 只有 HTTP 承载，事件也只来自 HTTP。有意的差异：事件里的 `Method`、`RequestURI` 各写自己传输看到的（gRPC 是动作的 HTTP 方法与调用的全名）。
- 指标：两条线各一个耗时直方图，名字与标签照 OpenTelemetry 语义约定：HTTP 是 `http_server_request_duration_seconds`，gRPC 是 `rpc_server_call_duration_seconds`。记录点就在各自写访问日志的那一处，指标里的耗时是日志里的同一个数；哪些结果算服务端自己的失败（`error_type` 有值）按各自协议的约定：HTTP 是状态码 500 及以上，gRPC 是约定列出的六种状态。长连接两边记进同一对指标 `gst_stream_active_connections`、`gst_stream_connection_duration_seconds`，`transport` 标签分出事件流、WebSocket 连接和 gRPC 流，`status` 分出正常结束与服务停机时结束；接住的 panic 两边记进 `gst_panics_recovered_total`，`kind` 标签分出两条线；因并发上限被拒的请求两边记进 `gst_requests_rejected_total`，`transport` 标签分出两条线。正在处理的请求数 `http_server_active_requests` 只有 HTTP 有：约定没有给 RPC 定义对应的指标。
- 追踪：HTTP 的 tracing 中间件与 gRPC 的 otelgrpc 各起服务端 span，trace id 都盖进 ctx；没带 W3C 头时两边都认 X-Trace-ID，但只认 W3C trace id 形态的值、其他值另生成（`execctx.TraceIDOf`，开关 OTel 都是这一条），并都把 trace id 回写给客户端（HTTP 的 `X-Trace-ID` 头、gRPC 的 `x-trace-id` 元数据）。服务端 span 的状态两边同口径（OTel HTTP 语义约定，otelgrpc 也照它）：成功和 4xx 留 Unset，5xx 或处理器在 ctx 上报了错设 Error，不设 Ok。
- panic：两边共用 logger.Recovery 写 recovery.log，一条带字段的记录，error 是那次 panic、error_stack 指到出错的那一行、带 trace id，HTTP 另记请求行与请求头、gRPC 另记 rpc 全名；同时记在 span 上、计进 `gst_panics_recovered_total`。HTTP 在响应还没写出时答信封；已经开始写出（流式）时不再追加任何内容，把 panic 记到 ctx 上让访问日志与 span 带上，并在链的最外层中止这条连接（HTTP/2 是重置这条流），客户端读到的是被打断的响应，不是一份看似完整的短响应。处理函数自己 `panic(http.ErrAbortHandler)` 同样中止连接，不记日志、不计数。gRPC 的 panic 答 Internal，流也一样。
- 测试：`testutil.Run` 同时起两个空闲端口的监听，`testutil.NewGRPCClient(t)` 经框架的 gRPC 客户端（`internal/grpcclient`）建一条连到 `testutil.GRPCTarget()` 的连接；测试二进制没注册任何 gRPC 服务（声明 TestMain 的文件没导入 `pb` 包）时 `GRPCTarget()` 直接 panic 点名要加的导入；`gg gen` 每次运行都让外部测试包里声明 TestMain 的文件随 main.go 空白导入 `pb`（和 `interceptor`），漏了或多了由 gg check 的「TestMain imports」规则报出。

## 8. 包与文件地图

项目开发者只看得到公开包；internal 里是框架自己的实现。`dsl`、`router`、`service` 只做转发；`middleware`、`interceptor` 与 `grpc` 只对挂载与调用入口转发，项目自己挂的中间件与拦截器和生成代码用的转换函数、`Bearer` 实现就在公开包里。

| 包 | 归属 | 职责 |
|---|---|---|
| `dsl` → `internal/dsl` | 共用 | 关键字、解析、校验；`HTTPOnlyAction` 是「哪些动作只有 HTTP 承载」的单点 |
| `internal/modelsource` | 共用 | 从模型源码读出的模型元信息：设计、路由与参数、service 文件的位置，生成器、检查与 pb 推导共用 |
| `internal/pbschema` | 共用 | rpc、protobuf 包与 Go 包的命名规则（`RPCName`、`AppName`）；从模型推导 protobuf 定义并与 pb/ 下已提交的文件对账，认不出的形状与破坏线上契约的改动在这里成为诊断；gen 与 check 各自只依赖它 |
| `internal/gggen` | 共用 | 所有生成器；子包 `pb` 把 pbschema 推导出的定义打印成 .proto、出适配层与注册文件并驱动插件 |
| `internal/ggcheck`、`ggprune`、`ggmodule` | 共用 | 业务项目的静态检查、过期产物清理、模块复制（中间件与拦截器一起管） |
| `internal/gghelper` | 共用 | gg 的运行帮手；`PinnedCommand` 把固定版本的 protoc 插件与 golangci-lint 编到用户缓存目录再运行 |
| `router` → `internal/router` | HTTP | gin 引擎、路由注册、认证组、Run / Stop |
| `httpclient` | HTTP | 出站客户端：调用其他 gst 服务的 HTTP 接口，也是接口测试发请求的入口；熔断经 `internal/transport/circuitbreaker` |
| `middleware` → `internal/middleware` | HTTP | 内建链、`Register / RegisterAuth`；公开包另带项目挂的中间件 |
| `internal/controller` | 共用 | HTTP handler、gRPC 调用工厂、流的运行时、十个标准动作的流程、操作审计的记录点、校验与错误映射；文件名以 `_http.go` 结尾的只服务 HTTP，以 `_grpc.go` 结尾的只服务 gRPC，其余两条线共用，引用方向由 lint 守住 |
| `grpc` → `internal/grpcserver`、`internal/interceptor`、`internal/grpcstatus`、`internal/grpcclient`（调用函数与流经 `internal/controller`；熔断的哨兵错误经 `internal/transport/circuitbreaker`；转换函数与 `Bearer` 实现在本包） | gRPC | 生成代码与项目用的入口：`Register`、`Method`、十个 `XxxCall`、`ServiceCall`、三种流的调用、转换函数、`Bearer / WithCaller / CallerOf / Route / StatusError`，以及调用其他服务的 `NewClient / WithCircuitBreaker / ErrCircuitBreakerOpen` |
| `interceptor` → `internal/interceptor`（`Register / RegisterAuth`；项目挂的拦截器实现在本包） | gRPC | `Register / RegisterAuth` 与项目挂的拦截器，随 module copy 复制进项目的拦截器也以本包为源 |
| `internal/grpcserver` | gRPC | 监听、服务登记、health 与反射、Run / Drain / Stop |
| `internal/interceptor` | gRPC | 拦截器链（`ServerOptions`）、`Register / RegisterAuth`、调用范围、recovery、deadline、并发上限、指标、调用者与方法说明 |
| `internal/grpcstatus` | gRPC | 状态映射：把框架的错误变成调用的 status；哪些状态算服务端自己的失败（`IsServerError`），服务端指标与客户端熔断共用 |
| `internal/grpcclient` | gRPC | 出站客户端：默认轮询、带追踪号与 W3C 追踪、出站耗时指标、按方法的熔断；测试支撑与框架自己的测试也经它拨号 |
| `audit` → `internal/audit` | 共用 | 操作审计：进行中的事件、项目登记的出口、service 往事件里补信息的四个函数 |
| `internal/requestctx`、`internal/gst` | 共用 | 请求元数据与 `ServiceContext`、流对象接口，两种传输各自填充 |
| `internal/transport/streamctx`、`internal/transport/inflight`、`internal/transport/ratelimit`、`internal/transport/circuitbreaker` | 共用 | `internal/transport` 下是只为两条线共用而建的包：流在服务停机时结束的 ctx 与那句关闭文案；同时处理的请求数上限，两条线从同一个计数里取名额；项目挂的限流器的令牌桶，两条线的适配层从同一份算法取判定；HTTP 客户端与 gRPC 客户端的熔断，同一份算法、同一个丢弃计数 |
| `authz/rbac` | 共用 | `Enforce`：授权判定的唯一实现 |
| `testutil` | 共用 | 真容器、两个监听、`GRPCTarget()` 与 `NewGRPCClient()` |
| `examples/demo`、`examples/cluster` | 共用 | demo 是入门示例（gRPC 示例在 model/board），cluster 是多副本、gRPC、WebSocket 与会话认证的实弹验证项目 |

## 9. 与 AIP、Buf 的有意差异

生成的 .proto 过 buf lint 的 STANDARD 规则，只报 PACKAGE_VERSION_SUFFIX（模型和 Payload/Result 类型的导出字段由 gg check 的「JSON tag naming」规则钉在 snake_case 上；它们嵌套引用的命名类型不在该规则之内，照抄外部契约的 camelCase 键会多报 FIELD_LOWER_SNAKE_CASE）；下面是与 Google 的 API 设计规范（AIP）和 Buf 风格指南对不上、而且是有意为之的地方，每条写明差在哪、为什么。

| 差异 | 规范怎么说 | gst 怎么做、为什么 |
|---|---|---|
| rpc 名单数、批量用 Many | AIP-132 要 `ListRecords` 复数，AIP-231/233/234/235 批量要 `Batch` 前缀 | rpc 名 = DSL 动作名 + 模型名（`ListRecord`、`CreateManyRecord`），和 HTTP 路由用同一套动作名，一个动作在两条线上一个名字 |
| 列表响应与分页 | AIP-132/158 要 `<resources>` 复数字段、不透明的 `next_page_token`、`total_size` | 响应是 `items`、`total` 加布尔 `has_more`（到没到头由它说，不发令牌），请求都带 `size`，按页码翻页的带 `page`、模型嵌 Cursor 的带 `cursor_*`，和 HTTP 契约同形，走同一个 urlquery 解析 |
| 过滤 | AIP-160 是一段字符串表达式 | `filters` 是结构化的 `{field, op, values}`，和 HTTP 的 `field[op]=value` 一一对应，运行期同一套拒绝规则；同一个过滤给两次，两线都答「duplicate query parameter: name[eq]」。两线有意不同的一处：值为空的过滤，gRPC 答 InvalidArgument（`values` 为空答 `filter "name" has no value`，含空串答 `filter "name" has an empty value`），HTTP 的空参数（`name=`）表示不按它过滤——查询串里留空的参数是常见写法，消息里明写一个过滤却留空是写错了 |
| update_mask | AIP-134 允许省略（省略即按已填字段）、必须支持 `*`；AIP-161 要求整字段与子字段路径都合法 | 必填，不认 `*`（等于 Update），只认顶层键、不点进字段内部，路径必须和 JSON 名精确相同（HTTP 的 body 键照 encoding/json 的规则匹配，只差大小写也算同一个键）：点名的字段整体替换，和 HTTP 的 PATCH 一致；点到 id、created_at 这类框架管理的字段、只在创建时写入的字段（如 tenant_id）或模型用 `binding:"readonly"` 声明为只读的字段时跳过（AIP-161/203 对只读字段的规定）、点到模型没有的字段拒绝（AIP-161） |
| 什么都没点到的补丁 | AIP-134 的掩码省略即按已填字段；RFC 7396 的空补丁 `{}` 合法、表示不改 | HTTP 的 `{}` 与只含模型没有的键的 body 照 encoding/json 的惯例忽略未知键、整行按原样写回并刷新 updated_at；gRPC 的掩码不剩可改字段时拒绝。两线有意不同的地方之一；每一处有意的差异都是 internal/controller 对照用例里显式的差异行，也都登记在这页 |
| 缺记录的请求 | AIP-203 把必填字段缺失定为 INVALID_ARGUMENT | 两线都答 400 / InvalidArgument，提示文字各按自己缺的东西说：HTTP 缺 body 答「request body is required」，gRPC 缺 record 字段答「record is required」。批量请求同理：`items`（批量删除是 `ids`）一项都没有，两线都答「items is required」「ids is required」；HTTP 连 body 都没有时仍答「request body is required」 |
| 请求里的租户 | AIP-203：OUTPUT_ONLY 字段出现在请求里时，服务端清掉它、不得因此报错；IMMUTABLE 字段被要求改动时应答 INVALID_ARGUMENT | gRPC 的 `tenant_id` 只出不进，生成的 FromProto 不读它，请求带了也照常处理、租户不变。HTTP 的请求体能带 `tenant_id`：创建时照样写成调用方的租户；整条更新（含批量）带了别的租户答 400，固定文案「The request contains invalid parameters.」，因为这一列只在创建时写，答成功会让客户端以为记录挪了租户；补丁两线都跳过这个键（它是框架管理的字段）。跨租户身份经 HTTP 创建时可以在请求体里点名租户，经 gRPC 点不了；没有可退回的请求租户又没点名时，两线都答 400 / InvalidArgument |
| 包名无版本段 | Buf 的 PACKAGE_VERSION_SUFFIX 要 `v1` 这样的后缀 | gst 没有 API 版本，包名就是项目名加目录 |
| 不生成枚举 | AIP-126 用 enum | 字符串枚举保持 string，取值列在字段注释里，HTTP 与数据库里都是字符串 |
| Delete 的响应 | AIP-135 返回 `google.protobuf.Empty` | 每个 rpc 独享自己的空 `DeleteXxxResponse`，照 Buf 风格指南，日后加字段不换类型 |
| 不写 HTTP 注解 | AIP 用 `google.api.http`、`google.api.field_behavior` 标路由与必填 | 没有 gateway，路由与 HTTP 方法由注册物描述（`grpc.Method`），必填由模型的 binding tag 决定，.proto 不标注 |
| proto3 表达不了的形态 | proto3 的标量没有「未设置」，repeated 与 map 的元素不能为 nil，`google.protobuf.Value` 的数字是 double | 这些照 protobuf 的本性走，写在这里不另加机制：切片、map 的 nil 与空过线后分不开（nil 的 JSONSlice 经 gRPC 写库是空数组还是 null 取决于对端怎么发）；`[]*T`、`map[K]*T` 里指向消息的 nil 元素过线变成空消息、解出来是零值（指向标量的指针元素 gg gen 直接拒绝，无从表达「未设置」）；any 与 JSON 对象字段里超过 2^53 的整数经 Value 丢精度，NaN 与无穷按 Value 的 JSON 映射变成字符串 "NaN"、"Infinity"；集合、map 值与可选字段里的零值时间、零值日期编成 0001-01-01 再读回零值 |

这页跟着代码走：拦截器链、映射表、产物名、差异清单以仓库为准，改了代码就改这页。两线对同一输入的答复由 internal/controller 的对照用例 TestTransportsAnswerTheContractAlike 逐场景比对（状态码按第 4 节的映射、msg 逐字、点名的字段、落库结果），有意的差异在它的表里是显式的差异行：改了一边它先红，新增一处差异要同时写进表和这页。流动作的两个入口由 TestTransportsCarryAStreamAlike 同样比对，差异写在第 6 节。
