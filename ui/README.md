# LitePay · shadcn/ui

`components/` 存放官方 `new-york-v4` 注册表的 React 组件源码，版本固定于提交 `c1ead5c92572ce6e95dc7bb3221feaf2b3aa59a7`。买家收银台与商户后台页面均由这些基础组件拼装；金额计算、权限校验、路由与 HTML 上下文转义仍在服务端 Go 运行时完成。浏览器只加载服务端渲染出的 HTML、一份带内容哈希的同源组件样式表和原有带 `nonce` 的交互脚本。[官方组件目录](https://ui.shadcn.com/docs/components) · [上游源码快照](https://github.com/shadcn-ui/ui/tree/c1ead5c92572ce6e95dc7bb3221feaf2b3aa59a7/apps/v4/registry/new-york-v4/ui)

## 修改与构建

在仓库根目录使用 Node.js 22 与 npm 执行下列命令。首次安装依赖或锁文件更新时，先运行第一条命令：

```sh
npm ci --prefix ui --ignore-scripts
make ui
make check-ui
make check-copywriting
go test ./...
```

- **模板写法**：编辑 `ui/templates/*.html`，保持现有的 Go 分支、字段、循环与模板调用。`variant`、`size`、`as` 等组件属性在构建时解析（例如用 `as` 让 `CardTitle` 渲染为 `h2`）；普通 HTML 属性支持按请求填值，如 `data-copy="{{.Amount}}"`。`<ui-input ... />` 必须自闭合，不要动态拼接组件标签名。
- **构建产物**：`make ui` 在开发机上执行 React 静态渲染，将 DOM 结构、属性与 Tailwind 工具类抽离并合并到组件样式表，保留 Go 模板动作后输出至 `internal/server/templates/` 和 `internal/server/static/ui/`。发布前需将组件源码与生成产物一并提交；`make check-ui` 仅作一致性校验，两者不同步时 CI 会失败。
- **色彩与主题映射**：配色唯一数据源是 [tokens.html](../internal/server/templates/tokens.html)，遵循 **Minimal Monochrome Neutral（极简中性黑白灰）** 体系（浅色中性底面 `#fafafa`/`#ffffff`、深黑文字 `#09090b`、近黑主强调色 `#18181b`、纯黑后台顶栏 `#09090b`、建筑感 `6/8/12px` 圆角；深色模式切换至 `#09090b`/`#111113` 底面、`#fafafa` 文字与纯白主操作按钮，`--ok`/`--warn`/`--danger` 严格保留给状态徽章与告警提示）。[styles.css](styles.css) 将 `--accent`、`--text`、`--surface`、`--line` 等语义 Token 映射到 Tailwind v4 的 `--color-primary`、`--color-foreground`、`--color-card` 等主题变量，深色模式随 `data-theme="dark"` 自动切换。组件外观优先通过 `variant` 或共用样式调整，页面内嵌样式负责金额主次、编号步骤条、可用通道的本站成功率标签（不可用渠道不显示）、窄屏表格重排与 `44px` 最小触控尺寸。
- **动态交互边界**：订单状态轮询片段与 Token 定义保持原生 Go 模板。全站主题切换采用单图标按钮 `[data-theme-toggle]`（`.theme-toggle`）：首次访问响应 `prefers-color-scheme`，点击在浅色与深色间切换——切回与系统一致的配色时清除 `localStorage`（`litepay-theme`）并恢复跟随系统变化，否则写入 `litepay-theme`，跨页面及跨标签实时同步（通过 `aria-label`/`title` 标明切换动作，不设 `aria-pressed`）；危险表单确认（`form[data-confirm]`）由 `theme_script` 统一接管，通过动态创建的无障碍原生 `<dialog class="lp-confirm-dialog">` 弹窗替代浏览器 `window.confirm()`（支持 `Escape` 与背景点击取消，并兼容按钮 `form` 属性）；到账弹窗同样使用原生 `<dialog>` 管理焦点；设置页支持 `?view=` 查询参数同步与原生复选框提交。所有脚本均严格遵守 CSP `nonce` 约束，React 与组件编译工具只在开发构建阶段运行。
- **发布集成**：Go `embed` 直接打包已生成的模板、带哈希的 CSS 及第三方许可证文件，浏览器可跨页缓存 CSS。生产容器镜像不依赖 Node、npm、外部字体或 CDN。

## 组件覆盖

| 页面 | 使用组件 |
| --- | --- |
| 付款平台、币种与转账指令 | Card、Item、Button、Badge、Alert、Separator |
| 买家结果与错误页 | CardHeader、CardTitle、CardDescription、CardContent、Button |
| 管理员登录与后台错误页 | Card、Label、Input、Button、Alert |
| 概览、订单列表与订单详情 | Card、Table、Badge、Button、Input、NativeSelect、Alert |
| 商户接入与支付设置 | Card、Label、Input、Badge、Button、Alert |

升级组件时，先对比对应上游提交的差异并按原文保留许可证；新增组件需在构建入口注册并在页面中使用。更新依赖锁文件后重新执行 `make ui`，并按[浏览器视觉验收流程](../docs/design/visual-review.md)实测改动页面。历史重构对比图集参见[组件重构对照记录](../docs/design/reviews/shadcn/README.md)。
