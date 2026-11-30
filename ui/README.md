# LitePay · shadcn/ui

`components/` 中是官方 new-york-v4 注册表的 React 源码，固定于提交 `c1ead5c92572ce6e95dc7bb3221feaf2b3aa59a7`。买家和商户页面由这些组件组成。Go 在请求时继续处理金额、权限、表单、路由及模板上下文转义。浏览器使用服务端返回的 HTML、一份同源组件 CSS 和原有带 nonce 的交互脚本。[官方组件目录](https://ui.shadcn.com/docs/components) · [对应的上游源码](https://github.com/shadcn-ui/ui/tree/c1ead5c92572ce6e95dc7bb3221feaf2b3aa59a7/apps/v4/registry/new-york-v4/ui)

## 修改与构建

从仓库根目录使用 Node.js 22 和 npm。第一次安装，或锁文件变更时，执行第一条命令。

```sh
npm ci --prefix ui --ignore-scripts
make ui
make check-ui
make check-copywriting
go test ./...
```

- 编辑 `ui/templates/*.html`。使用现有的 Go 分支、字段、循环与模板调用。组件属性 `variant`、`size` 和 `as` 在构建时确定，`as` 用于语义元素，例如让 CardTitle 输出 h2。普通属性支持按请求填值，如 `data-copy="{{.Amount}}"`。Input 用自闭合写法。避免动态拼组件名。
- `make ui` 在开发机上执行实际组件的 React 静态渲染，提取其 DOM、属性和 Tailwind 类。编译器将重复类组合并到组件样式表，保留 Go 模板动作，输出至 `internal/server/templates/` 与 `internal/server/static/ui/`。将组件源和这些生成物一起提交。`make check-ui` 只校验，两者失配时 CI 会报错。
- 配色源是 [tokens.html](../internal/server/templates/tokens.html)。Tailwind 的语义颜色在 [styles.css](styles.css) 映射，深色跟随站点的 `data-theme`。组件外观优先用 variant 或共享样式修改。页面 CSS 处理金额主次、表格响应式和最低触控尺寸。
- 订单状态轮询片段和 Token 仍是原生 Go 模板。到账对话框用原生 dialog 处理焦点，设置开关用原生 checkbox 提交表单，事件处理沿用现有脚本。组件库与 React 都只运行在开发构建阶段。
- 发布继续使用项目已有流程。Go embed 直接携带已生成的模板、CSS 和第三方许可，CSS URL 含文件内容哈希，浏览器可以跨页面复用。生产镜像无需 Node、npm、远程字体或 CDN。

## 组件覆盖

| 页面 | 主要组件 |
| --- | --- |
| 付款平台、币种和转账指令 | Card、Item、Button、Badge、Alert、Separator |
| 买家结果与错误 | CardHeader、CardTitle、CardDescription、CardContent、Button |
| 管理员登录、后台错误 | Card、Label、Input、Button、Alert |
| 概览、订单列表和详情 | Card、Table、Badge、Button、Input、NativeSelect、Alert |
| 商户接入和支付设置 | Card、Label、Input、Badge、Button、Alert |

升级组件时从对应上游文件比较改动，保留许可证；新增组件须在构建入口注册并使用。安装更新后的锁文件，重新构建，再按现有[浏览器验收流程](../docs/design/visual-review.md)实测改动的组件与页面状态。[本轮 22 组前后截图](../docs/design/reviews/shadcn/README.md)
