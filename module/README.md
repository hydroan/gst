# 模块开发指南

本文档记录内置模块开发约定，尤其是会通过 `gg module copy <name>` 复制到业务项目中的模块。

`module/<name>` 表示一套可复用的通用业务能力，不是单个 model、service 或 middleware 文件的简单集合。一个模块可以由 model、service、middleware、cronjob、provider/adapter、复制清单和接入说明共同组成；这些内容作为整体实现同一个业务域的对外契约。



## 核心规则

- 同一个模块通过 `gg module add <name>` 使用，和通过 `gg module copy <name>` 后再 `gg gen` 使用，必须得到相同的数据库表、路由、中间件、和 service 行为。
- 修改模块时必须同时检查 model、service、middleware、路由、module 注册、复制清单、测试和文档，避免 add 路径正常但 copy 路径缺文件、缺 adapter、缺 middleware。



## Design 契约

可复制模块需要同时支持两种使用方式：

- `gg module add <name>` 调用内置模块的 `Register()`，由它用 `module.Use` 和 `module.NewWrapper`（注册入口，在 `internal/module`）注册模型、服务和路由。
- `gg module copy <name>` 先复制 `internal/modulemodel/<name>` 的 DSL `Design()`，再通过 `gg gen` 生成业务项目本地的 router、service shell，最后合并框架侧 service 业务代码。

因此，模块的 DSL `Design()` 必须完整表达内置模块的对外契约，不能只为了生成 service 文件写一个近似定义。

必须保持一致的内容：

- 路由路径必须一致。`Design()` 中的 `Route(...)` 要和内置 module 传给 `module.NewWrapper(...)` 的路径一致，包括单复数、连字符、下划线和是否带业务前缀。
- action 集合必须一致。内置 module 注册了哪些 phase，`Design()` 就应该声明哪些 action；没有真实语义的 action 不要为了凑齐标准动作随手声明。
- exact 路由语义必须一致。内置 module 使用 `module.Exact(...)` 原样注册路径时，`Design()` 对应 action 必须写 `Exact()`，避免 `gg gen` 按资源路由布局追加后缀。
- public/auth 语义必须一致。内置 module 传给 `module.NewWrapper(..., public, ...)` 的是 public 时，`Design()` 对应 action 必须写 `Public()`；需要登录的 action 不写 `Public()`。
- request/response 契约必须一致。自定义请求、响应类型要通过 `Payload[T]()`、`Result[T]()` 写进 `Design()`，避免 copy 后生成默认模型签名。List、Get 是 HTTP GET 接口，禁止声明 `Payload[T]()`，只声明 `Result[T]()`，service 请求类型统一使用 `*model.Empty`。Import、Export 委托固定签名的 service 方法，禁止声明 `Payload[T]()` 和 `Result[T]()`。
- service 文件目标必须一致。存在自定义 service 代码的 action 必须写 `Service()`，每个 action 一个 service 文件；`Service("name")` 给文件起名，两个 action 写同一个名会被 gg gen 当撞车拒绝。



## 装配一致性

`Design()` 只覆盖模型、路由和 service。`Register()` 里其余的装配语句——安装框架钩子、挂中间件——copy 不会自动复现，必须按下面的规则声明，否则 add 路径正常而 copy 路径静默缺失。

- 模块的 `internal/moduleservice/<name>` 禁止用 `init()` 安装框架钩子。包只在被 import 时才链接，而 copy 路径的 import 来自生成的路由注册，项目屏蔽路由就会连带抹掉它，装配随之静默失效。可以写的 `init()` 只有两种，都只做登记、不做别的：登记译文的（见「提示的译文」），和用 `config.Register` 登记本模块配置段的（见「模块的配置」）。包没被链接时，它的提示发不出来、读配置的代码也不会运行，译文和配置段不在不影响什么。
- 需要安装的钩子实现必须导出，由 `Register()` 显式调用；copy 路径由项目自有装配代码调用同一个函数。实现在模块自己的 `internal/moduleservice/<name>` 里时，`requiredAssembly` 写它的框架路径，项目经复制后的包（`<项目>/service/<name>/…`）调用，`gg check` 按复制后的路径核对。
- 该实现文件如果不服务任何路由，必须写进 `module.json` 的 `includeSourceFiles`，否则 copy 不会带上它。
- copy 路径必须执行的装配调用写进 `module.json` 的 `requiredAssembly`，copy 结束时逐条提示还没做的，`gg check` 会强制项目做出该调用；`postNotes` 只保留机器检查不了的接入步骤。
- 中间件实现必须放在框架 `middleware/<file>.go` 并导出零参构造函数，同一文件和 handler 写进 `module.json` 的 `middleware`；`Register()` 不挂载它，add 路径由项目在自己的 `middleware/middleware.go` 里挂，和 copy 路径复制过去之后一样，顺序由项目定。实现写在 `module/<name>` 内部会让 copy 路径拿不到它。
- gRPC 拦截器同理：实现放在框架 `interceptor/<file>.go` 并导出零参构造函数，同一文件和 handler 写进 `module.json` 的 `interceptors`，项目在 `interceptor/interceptor.go` 里挂；copy 只在项目声明了 `GRPC()` 时复制它们。



## Service 文件边界

**公用辅助代码不要放进具体 action service 文件**

开发可复制模块时，多个 service action 共享的函数、类型、常量不要放在某一个具体 action 的 service 文件里，这类代码应放到独立 helper 文件中。

原因是 `gg module copy` 按类型信息闭包复制 helper 文件（详见 `internal/ggmodule` 的包文档）：被复制文件引用了「声明 service struct 但不被任何 DSL action 复制」的文件时，copy 会在 preflight 直接报错，共享代码必须挪进独立 helper 文件才能通过。

简单规则：

- action service 文件只放该 action 自身的 service struct、action 方法、hook 方法和强绑定该 action 的私有逻辑。
- 多个 action 共享的逻辑必须放到非 action service 文件中。
- provider/adapter 接口可以放在 service helper 文件中，但具体宿主 adapter 不要放在 `internal/moduleservice/<name>`。



## 模块的配置

模块要让部署调的设置，登记成框架配置系统里的一个配置段，不自己读环境变量：声明一个结构体，名字决定段名（`IAM` 对应 `[iam]`），
每个键用 `default` 标签给出生产上直接可用的默认值，再给它一个 `Validate() error`；在声明它的包的 `init` 里调用公开包 `config` 的
`config.Register`，用到的地方 `config.Get` 读取。框架启动时统一加载：键的取值是「环境变量 > 配置文件 > 默认值」，环境变量名是段名加键名的大写
（`[iam]` 的 `login_failure_limit` 对应 `IAM_LOGIN_FAILURE_LIMIT`），值读不出来或 `Validate` 不通过，启动直接失败并点名。
每个键的环境变量名在结构体旁边配一个同名常量，写法同框架的 `config` 包。子包不止一个的模块，把结构体放在单独的不带路由的子包里
（如 `internal/moduleservice/iam/iamconfig`），各子包都从它读。

copy 路径下这个段可能被登记两次：框架那份模块代码只要被链接进项目（iam 就是这样，公开的中间件包引用它的会话包），项目复制的那份就再登记一次。
配置系统只在两份形状完全相同时放行——结构体同名，逐个字段的名字、类型、标签（含默认值）都一样，字段用到的包内类型按名字和种类比；
有一处不同启动就报错。所以模块作者改配置段的键或默认值，等于要求 copy 路径的项目升级后重新复制；模块的 README 要写明
「复制过去的配置结构体不要改，换值用环境变量或配置文件」。

## 提示的译文

模块给客户端的固定提示（`gst.NewError`、`gst.NewErrorWithCause` 的文案）用英文写，每一句都是本包 `translations.go`
里的一个常量，名字以 `Msg` 结尾，调用处只写常量；译文由同一个文件的 `init` 登记，调用公开包 `i18n` 的
`i18n.Register`，每种语言一张表（`i18n.Chinese` 是简体，`i18n.TraditionalChinese` 是繁体、按台湾的用词写），键是句子的
常量，值是译文。项目把 `app.language` 配成中文时，这些提示按对应的译文作答。

```go
// The sentences the package answers a client with.
const (
	sampleSealedMsg   = "sample is sealed"
	sampleNotFoundMsg = "sample not found"
)

// init registers the translations of the sentences above.
func init() {
	i18n.Register(i18n.Chinese, map[string]string{
		sampleSealedMsg:   "样本已封存",
		sampleNotFoundMsg: "样本不存在",
	})
	i18n.Register(i18n.TraditionalChinese, map[string]string{
		sampleSealedMsg:   "樣本已封存",
		sampleNotFoundMsg: "樣本不存在",
	})
}
```

- 新增一句提示：在本包的 `translations.go` 里声明常量、在每张表里登记译文，调用处写常量；改写一句只改常量的值和它的译文。
- 句子多的包按功能分组：每组一个 `const` 块，块上写一句说明这组句子属于哪件事；译文表按同样的分组和顺序排，组与组之间
  空一行。同一件事只留一句话，不为不同的调用位置各写一句。
- 在框架仓库里，`make check`（框架自检，只检查框架自己的代码）会报出：直接写在调用处的句子、名字不以 `Msg` 结尾的
  句子常量、没有译文的句子、写在别的文件里的登记、键不是本文件常量的译文，以及除了登记之外没有任何地方在用的句子常量。
  每个调用方都会丢掉或再包一层、原样到不了客户端的业务错误也会报出来：这种地方用普通错误（`errors.New`、`errors.Wrap`），
  它不是给客户端的句子，不登记译文。
  模块复制进项目之后不在它的检查范围：项目在复制来的代码里加句子，照同样的写法声明常量并登记译文；没登记译文的句子
  按原文回答。
- 运行时拼出来的文案（`fmt.Sprintf`、`err.Error()`）登记不了译文，原样作答。
- `gg module copy` 复制用到这些常量的文件时，会把 `translations.go` 一起带走，不用写进 `module.json`。



## Provider 和 Adapter 边界

当模块需要宿主项目提供某种能力时，不要让 `internal/moduleservice/<name>` 直接 import 具体业务 model 或基础设施实现。模块 service 只依赖自己定义的最小接口，注册层或项目侧 adapter 负责把宿主实现转换成模块需要的抽象对象。

以 `module/mfa` 为例：

- `internal/moduleservice/mfa` 定义 `AccountAdministrator`，管理端 MFA 流程只关心「当前操作者是否有权管理目标账号的绑定」。
- `internal/moduleservice/mfa` 的 admin status/reset 流程通过 `currentAccountAdministrator()` 完成授权判定，未安装 adapter 时安全默认全部拒绝，不 import IAM 实现。
- `module/mfa/iam_account_administrator.go` 是框架内置 IAM adapter，把框架 IAM 的租户管理员规则转换成 `servicemfa.AccountAdministrator`。
- `module/mfa/register.go` 安装内置 adapter；业务项目通过 `gg module copy mfa` 后，应在 `service/mfa` 之外的项目自有文件里调用 `servicemfa.SetAccountAdministrator(...)`。
- `module/mfa/module.json` 的 `postNotes` 必须提示 copy 后需要补齐项目自有 adapter。

设计新的 provider/adapter 边界时遵守这些规则：

- service 接口只暴露模块真实需要的数据，不透传宿主项目的完整领域模型或基础设施对象。
- adapter 命名应该表达被适配的宿主能力，service 接口命名应该表达模块需要的能力；不要在通用文档中规定固定命名模板。
- service 层必须提供安全默认实现。没有安装 adapter 时应返回明确配置错误，不应 panic，也不应悄悄放行安全流程。
- adapter 负责调用宿主项目能力并做错误归一；service 负责模块自身状态和业务规则。
- 如果 copy 后项目必须实现 adapter，需要在 `module.json` 的 `postNotes` 中写清楚接入入口和必要步骤，不规定具体文件名。



## 复制清单

如果模块复制需要跳过框架源文件、复制中间件或输出复制后的接入提示，在模块目录放置 `module.json`：

```json
{
  "copy": {
    "excludeSourceFiles": [
      "internal/modulemodel/<name>/<file>.go"
    ],
    "middleware": [
      {
        "sourceFile": "middleware/authz.go",
        "scope": "auth",
        "handler": "Authz"
      }
    ],
    "postNotes": [
      "在项目接入层安装模块所需的 adapter。"
    ]
  }
}
```

- `excludeSourceFiles` 使用 framework root 相对路径，表示 `gg module copy` 不复制这些源文件，也不让它们参与 model/action 规划。
- `includeSourceFiles` 使用 framework root 相对路径，表示这些 service 源文件即使不被任何 action 引用也必须复制。
- `middleware[].sourceFile` 只能指向 framework `middleware/*.go` 源文件，目标固定复制到项目 `middleware/` 下的同名文件。
- `middleware[].scope` 只能是 `global` 或 `auth`，分别对应 `middleware.Register(...)` 和 `middleware.RegisterAuth(...)`。
- `middleware[].handler` 是 `sourceFile` 中返回 gin handler 的零参函数名，例如 `Authz`。
- `interceptors[]` 形状同 `middleware[]`：`sourceFile` 指向框架 `interceptor/*.go`，复制到项目 `interceptor/` 下的同名文件，`scope` 对应 `interceptor.Register(...)` 和 `interceptor.RegisterAuth(...)`，`handler` 是返回 `grpc.Interceptor` 的零参函数名；项目没有 `GRPC()` 模型时不复制。
- `requiredAssembly[]` 声明项目必须做出的装配调用，字段为 `import`（包全路径）、`function`（导出函数名）和 `reason`（缺失后果），由 `gg check` 强制。
- `postNotes` 只在复制成功后输出，用于提示项目侧必须补齐、且机器检查不了的 adapter、配置或初始化步骤。
