# 设计资料与 Skill 调用策略

2026-11-30 按七个官方仓库默认分支的 HEAD 核对 README、相关指引和分发方式。适用环境为 Go 服务端模板、原生 HTML/CSS/JS、严格 CSP。项目以只读方式引入选定资料，开发时可用 `sh scripts/design-source.sh --list` 列出入口。具体操作从项目根运行，例如 `sh scripts/design-source.sh vercel-web`。安装命令仅用于说明上游如何分发。

## 按任务选入口

| 触发条件 | 读哪份资料 | 此轮的产出与边界 |
| --- | --- | --- |
| 已有页面的阅读顺序有争议，或用户指出某处像模板 | Impeccable critique | 一张实际截图、一个受阻任务、能定位到组件的修复建议。产品既有规范能回答的小修直接改。 |
| 表单、键盘、浅深色、触屏改动 | Vercel web-design-guidelines | 按改动文件查语义与行为，再用浏览器验证。与 Impeccable audit 重合时选一个技术清单。 |
| 某项交互没有本地先例 | UI UX Pro Max 的 UX 数据 | 只检索具体问题，例如多字段错误反馈。避免生成平行的设计主文档。 |
| 引入面向新使用者的页面 | Anthropic frontend-design | 先明确使用者、任务和内容，再提出设计方向。需要参考设计文档的结构时查 awesome-design-md。 |
| 用户明确要求探索品牌展示页 | Taste Skill | 只参考展示方向和多视口验证。交易面沿用收款任务需要的密度。与 frontend-design 二选一。 |
| 现有过渡影响状态辨识或操作速度 | Emil review-animations | 明确该过渡传达什么，检查减少动态效果和重复触发；在浏览器复测相应状态。 |
| 普通文案、数字溢出、组件复用或纯后端任务 | 本地 DESIGN.md 或按原工程流程开发 | 无须启动外部 Skill。反馈以用户在本项目中的确认为准。 |

同一任务分阶段选择主参考。例如先用 critique 找出金额层次问题，修复后才用 web-design-guidelines 查键盘和焦点。若来源建议互相冲突，先满足业务准确性、安全、可访问性和当前用户要求，再应用项目规范；外部建议只在能解释具体任务收益时采用。多份资料给出同一建议只记录一个问题。

## Impeccable

核对提交 `89dd7ea1627fa5a68fc528212293fa9e46ee8972`。CLI 声明 Node ≥18.19。上游入口为 `npx impeccable install`，支持 Codex；也可从受审版本手工复制项目级 `.agents/skills/impeccable`。LitePay 的入口是直接阅读 [critique](https://github.com/pbakaus/impeccable/blob/89dd7ea1627fa5a68fc528212293fa9e46ee8972/.agents/skills/impeccable/reference/critique.md) 和 [audit](https://github.com/pbakaus/impeccable/blob/89dd7ea1627fa5a68fc528212293fa9e46ee8972/.agents/skills/impeccable/reference/audit.md) 两份审查指引。其设计启发来自 Anthropic frontend-design，同一轮页面审查选择一个主导来源即可。[安装说明](https://github.com/pbakaus/impeccable/blob/89dd7ea1627fa5a68fc528212293fa9e46ee8972/README.md) · [运行条件](https://github.com/pbakaus/impeccable/blob/89dd7ea1627fa5a68fc528212293fa9e46ee8972/package.json)

安装流程可配置编辑钩子，首次触发可能下载检测引擎。Live 模式可修改源码，并在特定情形下启动绕过审批和沙箱、继承环境的本机代理。新建视觉方向时还可能联网读取目录，关闭遥测仍可能发起目录请求。本项目的审查流程无需安装钩子、调用 Live 或调整支付页 CSP。仓库许可证为 Apache-2.0，分发其中的文件时应检查相应第三方声明。[上游使用与安全说明](https://github.com/pbakaus/impeccable/blob/89dd7ea1627fa5a68fc528212293fa9e46ee8972/README.md#live-mode) · [LICENSE](https://github.com/pbakaus/impeccable/blob/89dd7ea1627fa5a68fc528212293fa9e46ee8972/LICENSE) · [NOTICE](https://github.com/pbakaus/impeccable/blob/89dd7ea1627fa5a68fc528212293fa9e46ee8972/NOTICE.md)

## UI UX Pro Max

核对提交 `8dcc92c1970fa40d204dcdcce42bda9862371501`。上游用 npm 包 `ui-ux-pro-max-cli` 提供 `uipro init --ai codex`，安装器会写入项目模板。独立查询需要 Python 3，只依赖标准库和仓内数据。本次实际在该提交的临时检出目录运行下列命令，命中了「可聚焦的错误摘要」，适合多字段设置表单。下一次可替换查询文字，不需要在 LitePay 安装 CLI。[安装与兼容性](https://github.com/nextlevelbuilder/ui-ux-pro-max-skill/blob/8dcc92c1970fa40d204dcdcce42bda9862371501/README.md) · [检索入口](https://github.com/nextlevelbuilder/ui-ux-pro-max-skill/blob/8dcc92c1970fa40d204dcdcce42bda9862371501/src/ui-ux-pro-max/scripts/search.py)

```sh
python3 -IB src/ui-ux-pro-max/scripts/search.py 'error summary validation' --domain ux --max-results 1
```

`--persist` 会生成单独的设计主文档，`--tokens` 可导出另一套 tokens，项目采用按问题查询。上游仅维护最新发行版和 main 的安全修复；升级时可先比较固定版本的脚本、数据和变更记录。仓库采用 MIT，数据库记录的外部字体有独立许可元数据。[安全维护范围](https://github.com/nextlevelbuilder/ui-ux-pro-max-skill/blob/8dcc92c1970fa40d204dcdcce42bda9862371501/SECURITY.md) · [LICENSE](https://github.com/nextlevelbuilder/ui-ux-pro-max-skill/blob/8dcc92c1970fa40d204dcdcce42bda9862371501/LICENSE) · [字体许可](https://github.com/nextlevelbuilder/ui-ux-pro-max-skill/blob/8dcc92c1970fa40d204dcdcce42bda9862371501/src/ui-ux-pro-max/data/google-font-licenses.json)

## Taste Skill

核对提交 `952435f63acece7d2fcb4b4d3c1786c1c43603e0`。README 的选择性安装示例为 `npx skills add https://github.com/Leonxlnx/taste-skill --skill design-taste-frontend`，也提供 Codex 插件。其脚本需 Node 22+ 和本机 Chrome、Edge 或 Chromium，ffmpeg 可选。可检查 HTTP 服务提供的原生页面。当前版本聚焦企业网站；移到其他仓库的旧技能不属于本次引入范围。[README 与版本说明](https://github.com/Leonxlnx/taste-skill/blob/952435f63acece7d2fcb4b4d3c1786c1c43603e0/README.md)

借用真实页面、多视口截图和修复后复查的方法。上游为展示页准备的每屏一节、首屏入场和图片场景会挤走付款信息。技能还声明 Stop 钩子以运行 Node 检查脚本，额外照片、字体和图标可能联网。支付表面只取审查思路，无需运行宣传页的强制完工检查或加载其浏览器资源。仓库为 MIT，实际选用的照片应按各自授权署名。[技能和钩子](https://github.com/Leonxlnx/taste-skill/blob/952435f63acece7d2fcb4b4d3c1786c1c43603e0/skills/taste-skill/SKILL.md) · [LICENSE](https://github.com/Leonxlnx/taste-skill/blob/952435f63acece7d2fcb4b4d3c1786c1c43603e0/LICENSE) · [示例照片来源](https://github.com/Leonxlnx/taste-skill/blob/952435f63acece7d2fcb4b4d3c1786c1c43603e0/examples/v2/CREDITS.md)

## Anthropic Skills

核对提交 `e4bb5d960d87126ff3b3a8af1a104b7db67560ba`。官方 Claude Code 流程是 `/plugin marketplace add anthropics/skills` 后安装 `example-skills@anthropic-agent-skills`，其中还包含多项无关技能。LitePay 直接参考独立目录中的 Markdown，适用于 Codex 工作流及 Go 渲染页面，无需 Claude 运行时。frontend-design 和 webapp-testing 两个目录各自附 Apache-2.0 许可证。[官方说明](https://github.com/anthropics/skills/blob/e4bb5d960d87126ff3b3a8af1a104b7db67560ba/README.md) · [frontend-design 许可证](https://github.com/anthropics/skills/blob/e4bb5d960d87126ff3b3a8af1a104b7db67560ba/skills/frontend-design/LICENSE.txt) · [webapp-testing 许可证](https://github.com/anthropics/skills/blob/e4bb5d960d87126ff3b3a8af1a104b7db67560ba/skills/webapp-testing/LICENSE.txt)

frontend-design 的当前目录仅包含指引和许可证，适合从行业、读者和内容建立视觉方向。webapp-testing 用 Python Playwright 查看渲染结果，其可选服务包装器通过 shell 执行调用者提供的服务命令；本项目沿用自己的本机测试入口和合成数据。轮询页面需等待具体支付状态或控件就绪，避免依赖长时间网络空闲。两者分别回答「为何这样设计」和「页面实际如何工作」。[设计指引](https://github.com/anthropics/skills/blob/e4bb5d960d87126ff3b3a8af1a104b7db67560ba/skills/frontend-design/SKILL.md) · [测试指引](https://github.com/anthropics/skills/blob/e4bb5d960d87126ff3b3a8af1a104b7db67560ba/skills/webapp-testing/SKILL.md) · [服务启动脚本](https://github.com/anthropics/skills/blob/e4bb5d960d87126ff3b3a8af1a104b7db67560ba/skills/webapp-testing/scripts/with_server.py)

## VoltAgent Awesome DESIGN.md

这是公开网站的设计文档集。上游用法是将选中的 Markdown 放在项目根目录，任何能读文本的工具都能使用。Wise 示例把颜色拆成品牌、表面、文字、状态，再给组件列适用场景。LitePay 借用了这种组织方式，用自己的代码和值填写。上游标明 MIT，并说明第三方视觉身份属于各品牌；引用文档无需下载字体、图像或复刻品牌。日常只读选中的 Markdown。[仓库说明与许可说明](https://github.com/VoltAgent/awesome-design-md/blob/fcc70284932276d085f01ef9f83edde90b1258cb/README.md) · [Wise 文档样例](https://github.com/VoltAgent/awesome-design-md/blob/fcc70284932276d085f01ef9f83edde90b1258cb/design-md/wise/DESIGN.md)

本项目后续选定 Stripe 条目作为视觉参考。线上页展示色彩、字阶、组件与明暗预览；可用 `scripts/design-source.sh stripe` 读取该资料集 Git 版本的规范。映射结果以根 DESIGN.md 和真实浏览器截图为准。[指定的参考页](https://getdesign.md/stripe/design-md) · [版本化条目](https://github.com/VoltAgent/awesome-design-md/blob/fcc70284932276d085f01ef9f83edde90b1258cb/design-md/stripe/DESIGN.md)

## Vercel Agent Skills

官方分发入口为 `npx skills add vercel-labs/agent-skills`，README 标注 MIT。选用的 web-design-guidelines 目录只含两个 Markdown 文件。该版本把规则固定在仓内，已核对规则文件 SHA-256 与 SKILL.md 一致。语义 HTML、焦点、触屏、深色模式等条目可用于 Go 模板。React/Next、原生移动框架、带令牌的 CLI 与部署工具均有各自适用环境；购买者页面审查只需本地界面和选定清单。[分发与许可说明](https://github.com/vercel-labs/agent-skills/blob/5a37a6329fbad3666c3207392a6a7c0110e92efb/README.md) · [技能入口与校验值](https://github.com/vercel-labs/agent-skills/blob/5a37a6329fbad3666c3207392a6a7c0110e92efb/skills/web-design-guidelines/SKILL.md)

## Emil Kowalski Skills

README 提供 `npx skills@latest add emilkowalski/skills` 和 Claude Code 插件。仓库采用 MIT。review-animations 依靠文本指引与同目录 STANDARDS.md，可用于原生 CSS 交互，不要求引入动画库。付款等待、到账结果和后台高频操作优先即时反馈。learn-taste 的用户确认原则用于本项目的反馈记录；跨会话聊天、全局偏好文件和无关项目均不在此工作流的数据范围内。[安装与目录](https://github.com/emilkowalski/skills/blob/cdc447ac47ade70daa931b5134a56f9ba0b26e95/README.md) · [动效规则](https://github.com/emilkowalski/skills/blob/cdc447ac47ade70daa931b5134a56f9ba0b26e95/skills/review-animations/STANDARDS.md) · [反馈方法](https://github.com/emilkowalski/skills/blob/cdc447ac47ade70daa931b5134a56f9ba0b26e95/skills/learn-taste/SKILL.md) · [许可证](https://github.com/emilkowalski/skills/blob/cdc447ac47ade70daa931b5134a56f9ba0b26e95/LICENSE)

## 更新固定版本

需要新规则时，先比较旧 SHA 与候选提交的文档、许可证、脚本、依赖、网络访问及写入目录，再选取能解决当前问题的部分。同步更新此页的固定链接与只读入口，记录影响的本地规则，用同一合成订单复跑相关截图和测试。引用上游不授予执行代码、读取凭据或向外部传输页面的权限。上述检查覆盖所选入口与已知安装行为，未对七个仓库及其依赖做完整安全审计。
